package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestForkVersionOrder(t *testing.T) {
	order := []string{
		"v0.8.2-maxfork.5",
		"v0.8.2-maxfork.6.0-test9",
		"v0.8.2-maxfork.6.0-test13",
		"v0.8.2-maxfork.6.0",
		"v0.8.2-maxfork.6.1-test1",
		"v0.8.2-maxfork.6.1",
		"v0.8.3-maxfork.1",
	}
	for i := range order {
		a, ok := parseForkVersion(order[i])
		if !ok {
			t.Fatalf("%s not parsed", order[i])
		}
		for j := range order {
			b, _ := parseForkVersion(order[j])
			if a.less(b) != (i < j) {
				t.Fatalf("%s < %s = %v", order[i], order[j], a.less(b))
			}
		}
	}
	for _, bad := range []string{"v0.8.2", "dev", "v0.8.2-maxfork", "0.8.2-maxfork.6", "v0.8.2-maxfork.6;rm"} {
		if _, ok := parseForkVersion(bad); ok {
			t.Fatalf("%q parsed", bad)
		}
	}
}

func forkTestArchive(t *testing.T, files map[string]string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func forkTestServer(t *testing.T, tag string, archive []byte, sum string) *forkUpdater {
	mux := http.NewServeMux()
	mux.HandleFunc("HEAD /TDPDragon/quasar-bridge/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://"+r.Host+"/TDPDragon/quasar-bridge/releases/tag/"+tag)
		w.WriteHeader(http.StatusFound)
	})
	base := "/TDPDragon/quasar-bridge/releases/download/" + tag + "/"
	mux.HandleFunc("GET "+base+forkAsset, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(archive) })
	mux.HandleFunc("GET "+base+forkAsset+".sha256", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(sum)) })
	mux.HandleFunc("GET "+base+forkNotesAsset, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("- Экран\n")) })
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	u := newForkUpdater(filepath.Join(t.TempDir(), "config.json"))
	u.base, u.current, u.client = server.URL+"/TDPDragon/quasar-bridge", "v0.8.2-maxfork.6.0-test13", server.Client()
	return u
}

func TestForkUpdateCheckAndDownload(t *testing.T) {
	const tag = "v0.8.2-maxfork.6.0"
	archive := forkTestArchive(t, map[string]string{
		"./quasar-bridge": "#!/bin/sh\n[ \"$1\" = -v ] && echo " + tag + "\n",
		"led-painter":     "painter",
		"VERSION":         tag + "\n",
		"NOTES.md":        "- Экран\n",
	})
	hash := sha256.Sum256(archive)
	u := forkTestServer(t, tag, archive, hex.EncodeToString(hash[:])+"  "+forkAsset+"\n")
	status := u.status(t.Context(), true)
	if status["newer"] != true || status["latest"].(forkRelease).Tag != tag || status["latest"].(forkRelease).Notes != "- Экран" {
		t.Fatalf("status = %v", status)
	}
	stage := t.TempDir()
	if err := u.download(t.Context(), tag, stage); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(stage, "led-painter")); string(raw) != "painter" {
		t.Fatalf("led-painter = %q", raw)
	}
	if _, err := os.Stat(filepath.Join(stage, forkAsset)); !os.IsNotExist(err) {
		t.Fatal("archive left in the stage")
	}

	// A wrong checksum stops before anything is unpacked.
	bad := forkTestServer(t, tag, archive, strings.Repeat("0", 64)+"  "+forkAsset+"\n")
	stage = t.TempDir()
	if err := bad.download(t.Context(), tag, stage); err == nil || !strings.Contains(err.Error(), "Контрольная сумма") {
		t.Fatalf("bad checksum: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stage, "quasar-bridge")); !os.IsNotExist(err) {
		t.Fatal("unpacked despite a bad checksum")
	}
}

func TestForkUpdateRejectsStrangeArchives(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"extra file": {"quasar-bridge": "x", "config.json": "{}"},
		"path":       {"../quasar-bridge": "x"},
		"subdir":     {"bin/quasar-bridge": "x"},
	} {
		if err := extractForkRelease(bytes.NewReader(forkTestArchive(t, files)), t.TempDir()); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	// A Bridge that reports another version is not installed.
	stage := t.TempDir()
	_ = os.WriteFile(filepath.Join(stage, "VERSION"), []byte("v0.8.2-maxfork.6.0"), 0o644)
	_ = os.WriteFile(filepath.Join(stage, "quasar-bridge"), []byte("#!/bin/sh\necho v0.8.2-maxfork.5\n"), 0o755)
	if err := checkForkStage(t.Context(), stage, "v0.8.2-maxfork.6.0"); err == nil {
		t.Fatal("wrong binary version accepted")
	}
}

func TestForkUpdateNoNewer(t *testing.T) {
	u := forkTestServer(t, "v0.8.2-maxfork.6.0-test2", nil, "")
	status := u.status(t.Context(), true)
	if status["newer"] != false || status["error"] != "" {
		t.Fatalf("status = %v", status)
	}
	if u.unsupported() == "" {
		t.Fatal("the Mac counted as a speaker")
	}
	if _, err := u.install(t.Context()); err == nil {
		t.Fatal("install ran off the speaker")
	}
}

func TestForkUpdateNoReleases(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("HEAD /TDPDragon/quasar-bridge/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "http://"+r.Host+"/TDPDragon/quasar-bridge/releases")
		w.WriteHeader(http.StatusFound)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	u := newForkUpdater(filepath.Join(t.TempDir(), "config.json"))
	u.base, u.client = server.URL+"/TDPDragon/quasar-bridge", server.Client()
	if _, err := u.latestTag(t.Context()); err == nil || !strings.Contains(err.Error(), "нет ни одного релиза") {
		t.Fatalf("err = %v", err)
	}
}
