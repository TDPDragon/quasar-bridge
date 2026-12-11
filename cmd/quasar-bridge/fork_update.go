package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"quasarbridge/internal/update"
)

// Fork updates from the panel («Форк» → «Версия форка»). The upstream updater
// installs skrashevich releases into the standalone app/bin layout; the fork
// lives in /odm with led-painter, screen-painter and watchdog.sh next to the
// config, so it gets its own release asset and installer. Settings, rules and
// screens are never touched: only these files are replaced.
const (
	forkRepository  = "https://github.com/TDPDragon/quasar-bridge"
	forkAsset       = "quasar-bridge-maxfork-linux-arm64.tar.gz"
	forkNotesAsset  = "NOTES.md"
	forkUpdateDir   = "update"
	forkRollbackDir = "rollback"
	forkCheckEvery  = 10 * time.Minute
	forkFileLimit   = 64 << 20
)

//go:embed fork_update.sh
var forkApplyScript string

// forkFiles are the only names taken from a release archive.
var forkFiles = map[string]os.FileMode{
	"quasar-bridge": 0o755, "led-painter": 0o755, "screen-painter": 0o755,
	"watchdog.sh": 0o700, "VERSION": 0o644, forkNotesAsset: 0o644,
}

var forkTagPattern = regexp.MustCompile(`^v(\d+)\.(\d+)\.(\d+)-maxfork\.(\d+)(?:\.(\d+))?(?:-test(\d+))?$`)

// forkVersion orders fork versions: v0.8.2-maxfork.6.0-test13 < v0.8.2-maxfork.6.0
// < v0.8.2-maxfork.6.1. A test build counts as older than its release.
type forkVersion struct {
	nums [5]int
	test int // 0 for a release
}

func parseForkVersion(s string) (forkVersion, bool) {
	m := forkTagPattern.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return forkVersion{}, false
	}
	var v forkVersion
	for i := range v.nums {
		v.nums[i], _ = strconv.Atoi(m[i+1])
	}
	v.test, _ = strconv.Atoi(m[6])
	return v, true
}

func (a forkVersion) less(b forkVersion) bool {
	if a.nums != b.nums {
		for i := range a.nums {
			if a.nums[i] != b.nums[i] {
				return a.nums[i] < b.nums[i]
			}
		}
	}
	switch {
	case a.test == b.test:
		return false
	case a.test == 0:
		return false
	case b.test == 0:
		return true
	}
	return a.test < b.test
}

type forkRelease struct {
	Tag   string `json:"tag"`
	Notes string `json:"notes,omitempty"`
	URL   string `json:"url"`
}

// forkUpdateState is update/state.json, written by fork_update.sh.
type forkUpdateState struct {
	Phase   string `json:"phase"`
	Kind    string `json:"kind"`
	From    string `json:"from"`
	To      string `json:"to"`
	At      int64  `json:"at"`
	Message string `json:"message,omitempty"`
}

type forkUpdater struct {
	dir     string // next to config.json: led-painter, watchdog.sh, update/, rollback/
	exe     string
	current string
	client  *http.Client
	base    string // forkRepository, swapped in tests

	mu       sync.Mutex
	checked  time.Time
	latest   forkRelease
	checkErr string
	busy     bool
}

func newForkUpdater(configPath string) *forkUpdater {
	exe, _ := os.Executable()
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return &forkUpdater{
		dir: filepath.Dir(configPath), exe: exe, current: update.Version, base: forkRepository,
		client: &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// Downloads go through GitHub's CDN; only https and few hops.
			if req.URL.Scheme != "https" || len(via) > 5 {
				return errors.New("unexpected redirect")
			}
			return nil
		}},
	}
}

func (u *forkUpdater) path(parts ...string) string {
	return filepath.Join(append([]string{u.dir}, parts...)...)
}

// unsupported says why this install cannot update itself, or "".
func (u *forkUpdater) unsupported() string {
	switch {
	case runtime.GOOS != "linux" || runtime.GOARCH != "arm64":
		return "Обновление из панели работает только на колонке."
	case os.Geteuid() != 0:
		return "Bridge запущен не от root: заменить файлы он не сможет."
	case filepath.Base(u.exe) != "quasar-bridge":
		return "Не удалось найти файл Bridge."
	}
	if _, err := os.Stat(u.path("watchdog.sh")); err != nil {
		return "Рядом с настройками нет watchdog.sh: без сторожа Bridge после замены не поднимется."
	}
	if _, ok := parseForkVersion(u.current); !ok {
		return "Это сборка без номера версии форка, её обновляют вручную."
	}
	return ""
}

// latestTag asks GitHub where /releases/latest points: no API host, no token.
func (u *forkUpdater) latestTag(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u.base+"/releases/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "quasar-bridge-maxfork-updater")
	client := *u.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New("GitHub не отвечает. Проверьте, что у колонки есть интернет.")
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", errors.New("У форка пока нет ни одного релиза.")
	}
	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode/100 != 3 {
		return "", fmt.Errorf("GitHub ответил неожиданно (HTTP %d).", resp.StatusCode)
	}
	base, _ := url.Parse(u.base)
	if location.Scheme != base.Scheme || location.Host != base.Host {
		return "", errors.New("GitHub указал релиз на другом сайте.")
	}
	if strings.TrimSuffix(location.Path, "/") == base.Path+"/releases" {
		return "", errors.New("У форка пока нет ни одного релиза.")
	}
	tag, ok := strings.CutPrefix(location.Path, base.Path+"/releases/tag/")
	if !ok {
		return "", errors.New("GitHub указал релиз другого репозитория.")
	}
	if _, ok := parseForkVersion(tag); !ok {
		return "", fmt.Errorf("У последнего релиза непонятный номер версии: %q.", tag)
	}
	return tag, nil
}

func (u *forkUpdater) fetch(ctx context.Context, link string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "quasar-bridge-maxfork-updater")
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = errors.New("file too large")
	}
	return data, err
}

func (u *forkUpdater) assetURL(tag, name string) string {
	return u.base + "/releases/download/" + tag + "/" + name
}

func (u *forkUpdater) check(ctx context.Context, force bool) {
	u.mu.Lock()
	fresh := !u.checked.IsZero() && time.Since(u.checked) < forkCheckEvery
	u.mu.Unlock()
	if fresh && !force {
		return
	}
	release, errText := forkRelease{}, ""
	tag, err := u.latestTag(ctx)
	if err != nil {
		errText = err.Error()
	} else {
		release = forkRelease{Tag: tag, URL: u.base + "/releases/tag/" + tag}
		if notes, err := u.fetch(ctx, u.assetURL(tag, forkNotesAsset), 64<<10); err == nil {
			release.Notes = strings.TrimSpace(string(notes))
		}
	}
	u.mu.Lock()
	u.checked, u.latest, u.checkErr = time.Now(), release, errText
	u.mu.Unlock()
}

func (u *forkUpdater) readState() *forkUpdateState {
	raw, err := os.ReadFile(u.path(forkUpdateDir, "state.json"))
	if err != nil {
		return nil
	}
	var s forkUpdateState
	if json.Unmarshal(raw, &s) != nil {
		return nil
	}
	return &s
}

// running says whether fork_update.sh is still at work (it may not have
// cleaned up after a power loss, so old states do not count).
func (s *forkUpdateState) running() bool {
	if s == nil {
		return false
	}
	switch s.Phase {
	case "scheduled", "saving", "swapping", "rolling_back":
		return time.Since(time.Unix(s.At, 0)) < 5*time.Minute
	}
	return false
}

func (u *forkUpdater) rollbackVersion() string {
	raw, err := os.ReadFile(u.path(forkRollbackDir, "VERSION"))
	if err != nil {
		return ""
	}
	if _, err := os.Stat(u.path(forkRollbackDir, "quasar-bridge")); err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func (u *forkUpdater) status(ctx context.Context, force bool) map[string]any {
	reason := u.unsupported()
	u.check(ctx, force)
	u.mu.Lock()
	latest, errText, checked := u.latest, u.checkErr, u.checked
	u.mu.Unlock()
	newer := false
	if cur, ok := parseForkVersion(u.current); ok && latest.Tag != "" {
		next, _ := parseForkVersion(latest.Tag)
		newer = cur.less(next)
	}
	result := map[string]any{
		"current": u.current, "latest": latest, "newer": newer, "error": errText,
		"checked_at": checked, "unsupported": reason, "rollback": u.rollbackVersion(),
		"repository": u.base,
	}
	if s := u.readState(); s != nil {
		result["state"] = s
		result["running"] = s.running()
	}
	return result
}

func (u *forkUpdater) begin() error {
	if reason := u.unsupported(); reason != "" {
		return errors.New(reason)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.busy || u.readState().running() {
		return errors.New("Обновление уже идёт.")
	}
	u.busy = true
	return nil
}

func (u *forkUpdater) end() {
	u.mu.Lock()
	u.busy = false
	u.mu.Unlock()
}

// install downloads the latest release, checks it and hands it to fork_update.sh.
func (u *forkUpdater) install(ctx context.Context) (string, error) {
	if err := u.begin(); err != nil {
		return "", err
	}
	defer u.end()
	tag, err := u.latestTag(ctx)
	if err != nil {
		return "", err
	}
	cur, _ := parseForkVersion(u.current)
	if next, _ := parseForkVersion(tag); !cur.less(next) {
		return "", fmt.Errorf("Уже стоит %s, новее на GitHub нет.", u.current)
	}
	stage := u.path(forkUpdateDir, "next")
	_ = os.RemoveAll(stage)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return "", err
	}
	if err := u.download(ctx, tag, stage); err != nil {
		_ = os.RemoveAll(stage)
		return "", err
	}
	if err := u.launch(stage, tag, "install"); err != nil {
		return "", err
	}
	return tag, nil
}

func (u *forkUpdater) download(ctx context.Context, tag, stage string) error {
	sum, err := u.fetch(ctx, u.assetURL(tag, forkAsset+".sha256"), 4096)
	if err != nil {
		return fmt.Errorf("Не удалось скачать контрольную сумму релиза: %v.", err)
	}
	fields := strings.Fields(string(sum))
	if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != forkAsset {
		return errors.New("У релиза испорченный файл контрольной суммы.")
	}
	want, err := hex.DecodeString(fields[0])
	if err != nil || len(want) != sha256.Size {
		return errors.New("У релиза испорченный файл контрольной суммы.")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.assetURL(tag, forkAsset), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "quasar-bridge-maxfork-updater")
	resp, err := u.client.Do(req)
	if err != nil {
		return errors.New("Не удалось скачать релиз.")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Не удалось скачать релиз (HTTP %d).", resp.StatusCode)
	}
	archive := filepath.Join(stage, forkAsset)
	file, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(resp.Body, 3*forkFileLimit+1))
	if err != nil {
		return errors.New("Скачивание релиза прервалось.")
	}
	if n > 3*forkFileLimit || hex.EncodeToString(hash.Sum(nil)) != hex.EncodeToString(want) {
		return errors.New("Контрольная сумма релиза не сошлась, ничего не меняем.")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if err := extractForkRelease(file, stage); err != nil {
		return err
	}
	_ = os.Remove(archive)
	return checkForkStage(ctx, stage, tag)
}

func extractForkRelease(r io.Reader, stage string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return errors.New("Архив релиза испорчен.")
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errors.New("Архив релиза испорчен.")
		}
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag == tar.TypeDir && (name == "" || name == ".") {
			continue
		}
		mode, known := forkFiles[name]
		if !known || h.Typeflag != tar.TypeReg || h.Size > forkFileLimit {
			return fmt.Errorf("В архиве релиза лишний файл %q.", h.Name)
		}
		out, err := os.OpenFile(filepath.Join(stage, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, io.LimitReader(tr, forkFileLimit))
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
}

// checkForkStage makes sure the new Bridge is there and starts on this speaker.
func checkForkStage(ctx context.Context, stage, tag string) error {
	if raw, err := os.ReadFile(filepath.Join(stage, "VERSION")); err != nil || strings.TrimSpace(string(raw)) != tag {
		return errors.New("В релизе нет файла VERSION с его номером.")
	}
	bin := filepath.Join(stage, "quasar-bridge")
	if _, err := os.Stat(bin); err != nil {
		return errors.New("В релизе нет Bridge.")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "-version").Output()
	if err != nil || strings.TrimSpace(string(out)) != tag {
		return fmt.Errorf("Новый Bridge не запускается на этой колонке (%q).", strings.TrimSpace(string(out)))
	}
	return nil
}

// rollback brings back the version saved before the last update; the
// version running now becomes the one saved, so it works both ways.
func (u *forkUpdater) rollback(ctx context.Context) (string, error) {
	if err := u.begin(); err != nil {
		return "", err
	}
	defer u.end()
	version := u.rollbackVersion()
	if version == "" {
		return "", errors.New("Прошлой версии не сохранено: её сохраняет обновление из панели.")
	}
	stage := u.path(forkUpdateDir, "next")
	_ = os.RemoveAll(stage)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return "", err
	}
	for name, mode := range forkFiles {
		raw, err := os.ReadFile(u.path(forkRollbackDir, name))
		if err != nil {
			continue
		}
		if err := os.WriteFile(filepath.Join(stage, name), raw, mode); err != nil {
			return "", err
		}
	}
	if err := u.launch(stage, version, "rollback"); err != nil {
		return "", err
	}
	return version, nil
}

// launch runs fork_update.sh in its own session: it replaces the files,
// restarts Bridge through the watchdog and puts the old set back if the new
// Bridge does not come up.
func (u *forkUpdater) launch(stage, version, kind string) error {
	script := u.path(forkUpdateDir, "apply.sh")
	if err := os.WriteFile(script, []byte(forkApplyScript), 0o700); err != nil {
		return err
	}
	state, _ := json.Marshal(forkUpdateState{Phase: "scheduled", Kind: kind, From: u.current, To: version, At: time.Now().Unix()})
	if err := os.WriteFile(u.path(forkUpdateDir, "state.json"), state, 0o600); err != nil {
		return err
	}
	log, err := os.OpenFile(u.path(forkUpdateDir, "update.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command("/system/bin/sh", script, stage, u.exe, u.dir, u.current, version, kind)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (u *forkUpdater) register(register func(string, http.HandlerFunc)) {
	register("GET /diagnostics/api/fork/update", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		writeDiagnosticJSON(w, http.StatusOK, u.status(ctx, r.URL.Query().Get("check") == "1"))
	})
	register("POST /diagnostics/api/fork/update", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil {
			writeDiagnosticJSON(w, http.StatusBadRequest, map[string]string{"error": "Неверный запрос."})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
		defer cancel()
		var version string
		var err error
		switch body.Action {
		case "install":
			version, err = u.install(ctx)
		case "rollback":
			version, err = u.rollback(ctx)
		default:
			err = errors.New("Неизвестное действие.")
		}
		if err != nil {
			writeDiagnosticJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeDiagnosticJSON(w, http.StatusAccepted, map[string]string{"status": "scheduled", "version": version})
	})
}
