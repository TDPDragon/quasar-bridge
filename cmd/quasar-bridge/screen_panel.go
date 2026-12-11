package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"quasarbridge/internal/wire"
)

//go:embed diagnostics_screen.js
var screenJS string

// The 25×16 LED screen of the Station Max is drawn by the Yandex SDK. The
// cloud sends draw_led_screen directives with links to grey GIFs, the SDK
// keeps them in gif_cache and draws its own clock in between. screen-painter,
// a separate process like led-painter, can take the clock over; this file
// keeps its rules next to the Bridge config and shows the panel what Yandex
// puts on the screen.

const (
	screenRulesFile   = "screen.json"
	screenPreviewFile = "screen-preview.json"
	screenStatusFile  = "screen-status.json"
	screenBinaryFile  = "screen-painter"
	screenLockFile    = "screen-painter.lock"
	screenStopFile    = "screen-painter.disabled"
	screenVersion     = 1
	screenSeenLimit   = 48
	screenLibraryDir  = "screen-library" // свои экраны панели, по файлу <id>.json
	screenFramesMax   = 400              // кадров в одном экране
	screenItemsMax    = 60               // своих экранов
	screenBodyMax     = 2 << 20          // запрос на сохранение экранов
	screenImportMax   = 8 << 20          // загружаемая картинка
	screenPixels      = 25 * 16
)

var screenIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// Where the SDK keeps screen animations. Both trees are only read.
var (
	screenSDKFiles    = "/data/data/com.yandex.io.sdk/files"
	screenGIFCache    = "data/gif_cache"
	screenBuiltinGIFs = "system/frontal_animation/25x16"
	screenFaces       = []string{"classic", "bold", "tall", "dots", "binary", "bar"}
	// Sizes each face has in screen-painter, the native one first. An empty
	// size means native, so older rules draw as before.
	screenFaceSizes = map[string][]string{"classic": {"m", "s", "l"}, "bold": {"l", "s", "m"}, "dots": {"m", "l"}}
)

type screenClock struct {
	Face    string `json:"face"`
	Hour24  bool   `json:"hour24"`
	Colon   string `json:"colon"`         // blink | steady | off
	Seconds string `json:"seconds"`       // none | bar | dot
	Align   string `json:"align"`         // center | left
	Size    string `json:"size,omitzero"` // s | m | l, empty is the face's native size
	Hide    bool   `json:"hide,omitzero"` // only the picture, no time
	DX      int    `json:"dx,omitzero"`   // clock shift in dots, right +
	DY      int    `json:"dy,omitzero"`   // down +
}

// screenPicture is a picture or an animation under the clock: grey 25×16 frames.
type screenPicture struct {
	Frames []screenFrame `json:"frames"`
}

// screenItem is one of the user's own screens: a picture and a clock on top.
type screenItem struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Clock   screenClock   `json:"clock"`
	Picture screenPicture `json:"picture"`
	Created time.Time     `json:"created,omitzero"`
}

// screenSummary is what the panel needs to list a screen without its frames.
type screenSummary struct {
	ID      string      `json:"id"`
	Name    string      `json:"name"`
	Clock   screenClock `json:"clock"`
	Frames  int         `json:"frames"`
	Thumb   string      `json:"thumb,omitzero"` // the first frame
	Created time.Time   `json:"created,omitzero"`
}

// screenConfig is screen.json, the file screen-painter reads. Clock and
// Picture are a copy of the active screen, so the painter needs no library.
type screenConfig struct {
	Version int            `json:"version"`
	Source  string         `json:"source"` // yandex | mine
	Level   int            `json:"level"`
	Clock   screenClock    `json:"clock"`
	Screen  string         `json:"screen,omitzero"`
	Picture *screenPicture `json:"picture,omitzero"`
	// Scenarios: music / timer → yandex | clock | off (screen_scenes.go).
	Scenarios map[string]string `json:"scenarios,omitzero"`
}

type screenPreview struct {
	Clock   *screenClock   `json:"clock,omitzero"`
	Picture *screenPicture `json:"picture,omitzero"`
	Level   int            `json:"level,omitzero"`
	Seconds int            `json:"seconds,omitzero"`
	Stop    bool           `json:"stop,omitzero"`
}

func screenDefaults() screenConfig {
	return screenConfig{Version: screenVersion, Source: "yandex", Level: 100, Clock: screenClock{Face: "classic", Hour24: true, Colon: "blink", Seconds: "none", Align: "center"}}
}

func oneOf(name string, value *string, fallback string, allowed ...string) error {
	if *value == "" {
		*value = fallback
		return nil
	}
	if !slices.Contains(allowed, *value) {
		return fmt.Errorf("%s must be one of %s", name, strings.Join(allowed, ", "))
	}
	return nil
}

func (c screenClock) normalize() (screenClock, error) {
	for _, err := range []error{
		oneOf("clock face", &c.Face, "classic", screenFaces...),
		oneOf("clock colon", &c.Colon, "blink", "blink", "steady", "off"),
		oneOf("clock seconds", &c.Seconds, "none", "none", "bar", "dot"),
		oneOf("clock align", &c.Align, "center", "center", "left"),
	} {
		if err != nil {
			return c, err
		}
	}
	// A face without the chosen size is drawn at its own; the choice is kept
	// for when the face changes back.
	if c.Size != "" && !slices.Contains([]string{"s", "m", "l"}, c.Size) {
		return c, fmt.Errorf("clock size %q is not s, m or l", c.Size)
	}
	if c.DX < -24 || c.DX > 24 || c.DY < -15 || c.DY > 15 {
		return c, errors.New("clock shift is up to 24 dots sideways and 15 up or down")
	}
	return c, nil
}

func (p screenPicture) normalize() (screenPicture, error) {
	if len(p.Frames) > screenFramesMax {
		return p, fmt.Errorf("a screen holds up to %d frames", screenFramesMax)
	}
	frames := make([]screenFrame, len(p.Frames))
	for i, f := range p.Frames {
		px, err := base64.StdEncoding.DecodeString(f.PX)
		if err != nil || len(px) != screenPixels {
			return p, fmt.Errorf("frame %d is not 25×16", i+1)
		}
		if f.MS == 0 {
			f.MS = 100
		}
		if f.MS < 20 || f.MS > 60000 {
			return p, fmt.Errorf("frame %d lasts 20 to 60000 ms", i+1)
		}
		frames[i] = f
	}
	return screenPicture{Frames: frames}, nil
}

func (s screenItem) normalize() (screenItem, error) {
	if !screenIDPattern.MatchString(s.ID) {
		return s, fmt.Errorf("screen id %q is not valid", s.ID)
	}
	s.Name = strings.TrimSpace(s.Name)
	if s.Name == "" || utf8.RuneCountInString(s.Name) > 40 {
		return s, errors.New("screen name is 1 to 40 characters")
	}
	clock, err := s.Clock.normalize()
	if err != nil {
		return s, err
	}
	picture, err := s.Picture.normalize()
	if err != nil {
		return s, fmt.Errorf("screen %q: %w", s.Name, err)
	}
	s.Clock, s.Picture = clock, picture
	return s, nil
}

func (s screenItem) summary() screenSummary {
	sum := screenSummary{ID: s.ID, Name: s.Name, Clock: s.Clock, Frames: len(s.Picture.Frames), Created: s.Created}
	// The thumbnail is the first frame with something lit: animations often start dark.
	for _, frame := range s.Picture.Frames {
		if sum.Thumb == "" || strings.Trim(frame.PX, "A=") != "" && strings.Trim(sum.Thumb, "A=") == "" {
			sum.Thumb = frame.PX
		}
	}
	return sum
}

func (c screenConfig) normalize() (screenConfig, error) {
	if c.Version != 0 && c.Version != screenVersion {
		return c, fmt.Errorf("screen rules are version %d, this Bridge reads version %d", c.Version, screenVersion)
	}
	c.Version = screenVersion
	if err := oneOf("screen source", &c.Source, "yandex", "yandex", "mine"); err != nil {
		return c, err
	}
	if c.Level == 0 {
		c.Level = 100
	}
	if c.Level < 1 || c.Level > 100 {
		return c, errors.New("screen level is 1 to 100")
	}
	for name, mode := range c.Scenarios {
		if _, known := screenSceneDefaults[name]; !known {
			return c, fmt.Errorf("unknown screen scenario %q", name)
		}
		if mode != screenModeYandex && mode != screenModeClock && mode != screenModeOff {
			return c, fmt.Errorf("screen scenario %s must be yandex, clock or off", name)
		}
	}
	if c.Screen != "" && !screenIDPattern.MatchString(c.Screen) {
		return c, fmt.Errorf("screen id %q is not valid", c.Screen)
	}
	if c.Picture != nil {
		picture, err := c.Picture.normalize()
		if err != nil {
			return c, err
		}
		c.Picture = &picture
		if len(picture.Frames) == 0 {
			c.Picture = nil
		}
	}
	clock, err := c.Clock.normalize()
	c.Clock = clock
	return c, err
}

// screenSeen is one picture the cloud asked the speaker to show.
type screenSeen struct {
	URL   string    `json:"url"`
	Name  string    `json:"name"`
	Count int       `json:"count"`
	Last  time.Time `json:"last"`
}

type screenControl struct {
	dir, sdk string
	mu       sync.Mutex
	seenMu   sync.Mutex
	seen     []screenSeen
	sw       screenSwitch
	live     screenLive
}

func newScreenControl(configPath string) *screenControl {
	dir := os.Getenv("QUASAR_SCREEN_DIR")
	if dir == "" {
		dir = filepath.Dir(configPath)
	}
	sdk := os.Getenv("QUASAR_SCREEN_SDK") // a copy of the SDK files, for running the panel off the speaker
	if sdk == "" {
		sdk = screenSDKFiles
	}
	c := &screenControl{dir: dir, sdk: sdk}
	c.liveInit()
	if sdk != screenSDKFiles {
		c.seedFromCache()
	}
	return c
}

// seedFromCache fills the "what Yandex shows" list from the pictures in a
// copied gif_cache, so the panel has something to show off the speaker.
func (c *screenControl) seedFromCache() {
	files, _ := filepath.Glob(filepath.Join(c.sdk, screenGIFCache, "*", "https:,,*.gif"))
	now := time.Now().UTC()
	for i, file := range files {
		link := strings.ReplaceAll(filepath.Base(file), ",", "/")
		c.seen = append(c.seen, screenSeen{URL: link, Name: screenImageName(link), Count: 1, Last: now.Add(-time.Duration(i) * time.Minute)})
	}
}

func (c *screenControl) path(name string) string { return filepath.Join(c.dir, name) }

func (c *screenControl) exists(name string) bool {
	_, err := os.Stat(c.path(name))
	return err == nil
}

func (c *screenControl) load() (cfg screenConfig, saved bool, err error) {
	raw, err := os.ReadFile(c.path(screenRulesFile))
	if errors.Is(err, os.ErrNotExist) {
		return screenDefaults(), false, nil
	}
	if err != nil {
		return screenDefaults(), false, err
	}
	file := screenDefaults()
	if err := json.Unmarshal(raw, &file); err != nil {
		return screenDefaults(), true, fmt.Errorf("saved screen rules are damaged: %w", err)
	}
	cfg, err = file.normalize()
	if err != nil {
		return screenDefaults(), true, err
	}
	return cfg, true, nil
}

func (c *screenControl) write(name string, value any) error {
	raw, err := json.Marshal(value, json.Deterministic(true))
	if err != nil {
		return err
	}
	tmp := c.path(name + ".tmp")
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, c.path(name))
}

// painter describes the screen-painter process without touching the screen.
func (c *screenControl) painter() map[string]any {
	state := map[string]any{
		"installed": c.exists(screenBinaryFile),
		"running":   ringLocked(c.path(screenLockFile)),
		"stopped":   c.exists(screenStopFile),
	}
	raw, err := os.ReadFile(c.path(screenStatusFile))
	if err != nil {
		return state
	}
	var status map[string]any
	if json.Unmarshal(raw, &status) == nil && state["running"] == true {
		for _, key := range []string{"version", "source", "face", "config_error", "updated"} {
			if value, ok := status[key]; ok {
				state[key] = value
			}
		}
	}
	return state
}

func (c *screenControl) seenList() []screenSeen {
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	list := slices.Clone(c.seen)
	sort.SliceStable(list, func(i, j int) bool { return list[i].Last.After(list[j].Last) })
	return list
}

func (c *screenControl) state() (map[string]any, error) {
	cfg, saved, err := c.load()
	items, libErr := c.library()
	if len(items) == 0 {
		items = []screenItem{screenStarter(cfg)}
	}
	summaries := make([]screenSummary, len(items))
	for i, item := range items {
		summaries[i] = item.summary()
	}
	if cfg.Screen == "" {
		cfg.Screen = items[0].ID
	}
	cfg.Picture = nil // the panel reads frames from the library
	result := map[string]any{"config": cfg, "defaults": screenDefaults(), "saved": saved, "painter": c.painter(), "faces": screenFaces, "face_sizes": screenFaceSizes, "screens": summaries, "limits": map[string]int{"frames": screenFramesMax, "screens": screenItemsMax}, "yandex": c.seenList(), "builtin": c.builtin(), "switch": c.switchState(), "live": c.liveState()}
	if err = errors.Join(err, libErr); err != nil {
		result["load_error"] = err.Error()
	}
	return result, nil
}

// screenStarter is the screen the library starts with: the plain clock from
// screen.json. It is stored once the panel saves it.
func screenStarter(cfg screenConfig) screenItem {
	return screenItem{ID: "clock", Name: "Часы", Clock: cfg.Clock}
}

// library reads the user's screens, oldest first. A damaged file is skipped
// and reported, so one bad screen does not hide the others.
func (c *screenControl) library() ([]screenItem, error) {
	files, err := filepath.Glob(filepath.Join(c.path(screenLibraryDir), "*.json"))
	if err != nil {
		return nil, err
	}
	var items []screenItem
	var problems []error
	for _, file := range files {
		raw, err := os.ReadFile(file)
		var item screenItem
		if err == nil {
			err = json.Unmarshal(raw, &item)
		}
		if err == nil {
			item, err = item.normalize()
		}
		if err == nil && item.ID+".json" != filepath.Base(file) {
			err = errors.New("file name does not match the screen id")
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("screen %s is damaged: %w", filepath.Base(file), err))
			continue
		}
		items = append(items, item)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].Created.Equal(items[j].Created) {
			return items[i].Created.Before(items[j].Created)
		}
		return items[i].ID < items[j].ID
	})
	return items, errors.Join(problems...)
}

// screenItemByID gives one screen with its frames, the starter included.
func (c *screenControl) screenItemByID(id string) (screenItem, error) {
	items, _ := c.library()
	cfg, _, _ := c.load()
	if len(items) == 0 {
		items = []screenItem{screenStarter(cfg)}
	}
	for _, item := range items {
		if item.ID == id {
			return item, nil
		}
	}
	return screenItem{}, fmt.Errorf("screen %q not found", id)
}

// screenSave is one save from the panel: the rules, the screens that changed
// and the screens to remove.
type screenSave struct {
	Config  screenConfig `json:"config"`
	Screens []screenItem `json:"screens,omitzero"`
	Delete  []string     `json:"delete,omitzero"`
}

func (c *screenControl) save(request screenSave) (map[string]any, error) {
	cfg, err := request.Config.normalize()
	if err != nil {
		return nil, err
	}
	changed := make([]screenItem, len(request.Screens))
	for i, item := range request.Screens {
		if changed[i], err = item.normalize(); err != nil {
			return nil, err
		}
	}
	for _, id := range request.Delete {
		if !screenIDPattern.MatchString(id) {
			return nil, fmt.Errorf("screen id %q is not valid", id)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	stored, _ := c.library()
	// Work out the library after this save before touching any file.
	next := map[string]screenItem{}
	for _, item := range stored {
		next[item.ID] = item
	}
	for _, id := range request.Delete {
		delete(next, id)
	}
	now := time.Now().UTC()
	for i, item := range changed {
		if old, ok := next[item.ID]; ok && !old.Created.IsZero() {
			item.Created = old.Created
		} else if item.Created.IsZero() {
			item.Created = now.Add(time.Duration(i) * time.Millisecond)
		}
		changed[i] = item
		next[item.ID] = item
	}
	if len(next) > screenItemsMax {
		return nil, fmt.Errorf("up to %d screens", screenItemsMax)
	}
	var active screenItem
	found := false
	switch {
	case len(next) == 0:
		active, found = screenStarter(cfg), cfg.Screen == "" || cfg.Screen == "clock"
	case cfg.Screen != "":
		active, found = next[cfg.Screen]
	default: // the oldest screen, as the panel lists them
		for _, item := range next {
			if !found || item.Created.Before(active.Created) || item.Created.Equal(active.Created) && item.ID < active.ID {
				active, found = item, true
			}
		}
	}
	if !found {
		return nil, fmt.Errorf("screen %q not found", cfg.Screen)
	}
	if err := os.MkdirAll(c.path(screenLibraryDir), 0o755); err != nil {
		return nil, fmt.Errorf("screen library unavailable: %w", err)
	}
	for _, item := range changed {
		if err := c.write(filepath.Join(screenLibraryDir, item.ID+".json"), item); err != nil {
			return nil, fmt.Errorf("screen library unavailable: %w", err)
		}
	}
	for _, id := range request.Delete {
		if err := os.Remove(c.path(filepath.Join(screenLibraryDir, id+".json"))); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("screen library unavailable: %w", err)
		}
	}
	cfg.Screen, cfg.Clock, cfg.Picture = active.ID, active.Clock, nil
	if len(active.Picture.Frames) > 0 {
		cfg.Picture = &active.Picture
	}
	if err := c.write(screenRulesFile, cfg); err != nil {
		return nil, fmt.Errorf("screen rules unavailable: %w", err)
	}
	slog.Info("screen_rules_saved", "source", cfg.Source, "screen", cfg.Screen, "face", cfg.Clock.Face, "frames", len(active.Picture.Frames), "level", cfg.Level, "changed", len(changed), "deleted", len(request.Delete))
	return c.state()
}

func (c *screenControl) preview(request screenPreview) error {
	if request.Stop {
		request = screenPreview{Stop: true}
	} else {
		if request.Clock == nil {
			return errors.New("preview needs a clock")
		}
		clock, err := request.Clock.normalize()
		if err != nil {
			return err
		}
		request.Clock = &clock
		if request.Picture != nil {
			picture, err := request.Picture.normalize()
			if err != nil {
				return err
			}
			request.Picture = &picture
		}
		if err := ringRange("preview seconds", &request.Seconds, 1, 30, 8); err != nil {
			return err
		}
		if err := ringRange("preview level", &request.Level, 1, 100, 100); err != nil {
			return err
		}
	}
	if request.Stop {
		c.live.mu.Lock()
		c.live.previewUntil = time.Time{}
		c.live.mu.Unlock()
		c.kick()
		return nil
	}
	return c.showPreview(context.Background(), request)
}

// setRunning flips the switch watchdog.sh reads: with the stop file present
// it ends screen-painter, and the SDK keeps the screen to itself.
func (c *screenControl) setRunning(run bool) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if run {
		if err := os.Remove(c.path(screenStopFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("screen switch unavailable: %w", err)
		}
	} else if err := os.WriteFile(c.path(screenStopFile), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
		return nil, fmt.Errorf("screen switch unavailable: %w", err)
	}
	slog.Info("screen_painter_switch", "run", run)
	return c.state()
}

// observe records the pictures in draw_led_screen directives of a frame from
// the cloud. It only reads the frame; forwarding is not affected.
func (c *screenControl) observe(frame wire.Frame) {
	if c == nil || frame.Server == nil {
		return
	}
	r := frame.Server.GetEvent().GetAliceResponse()
	if r == nil {
		return
	}
	var urls []string
	for _, d := range r.GetResponse().GetDirectives() {
		if d.GetName() != "draw_led_screen" {
			continue
		}
		var payload map[string]any
		if p := d.GetPayload(); p != nil {
			payload = p.AsMap()
		} else if raw := d.GetPayloadRaw(); len(raw) > 0 {
			_ = json.Unmarshal(raw, &payload)
		}
		urls = append(urls, screenImageURLs(payload)...)
	}
	if len(urls) == 0 {
		return
	}
	now := time.Now().UTC()
	c.seenMu.Lock()
	defer c.seenMu.Unlock()
	for _, link := range urls {
		i := slices.IndexFunc(c.seen, func(s screenSeen) bool { return s.URL == link })
		if i < 0 {
			c.seen = append(c.seen, screenSeen{URL: link, Name: screenImageName(link)})
			i = len(c.seen) - 1
		}
		c.seen[i].Count++
		c.seen[i].Last = now
	}
	if len(c.seen) > screenSeenLimit {
		sort.SliceStable(c.seen, func(i, j int) bool { return c.seen[i].Last.After(c.seen[j].Last) })
		c.seen = c.seen[:screenSeenLimit]
	}
	slog.Info("screen_directive", "images", urls)
}

func screenImageURLs(payload map[string]any) []string {
	var urls []string
	sequence, _ := payload["animation_sequence"].([]any)
	for _, item := range sequence {
		entry, _ := item.(map[string]any)
		if link, _ := entry["frontal_led_image"].(string); link != "" {
			urls = append(urls, link)
		}
	}
	return urls
}

// screenImageName turns a cloud link into a short label, e.g.
// ".../led-production/weather/v1.4/clouds.gif" into "weather/clouds".
func screenImageName(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return link
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) > 0 && parts[0] == "led-production" {
		parts = parts[1:]
	}
	parts = slices.DeleteFunc(parts, func(p string) bool { return len(p) > 1 && p[0] == 'v' && strings.ContainsAny(p[1:2], "0123456789") })
	name := strings.TrimSuffix(strings.Join(parts, "/"), ".gif")
	if name == "" {
		return link
	}
	return name
}

// builtin lists the SDK's own screen animations, relative to its 25x16 folder.
func (c *screenControl) builtin() []string {
	root := filepath.Join(c.sdk, screenBuiltinGIFs)
	var names []string
	_ = filepath.WalkDir(root, func(p string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(p, ".gif") {
			if rel, err := filepath.Rel(root, p); err == nil {
				names = append(names, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	sort.Strings(names)
	return names
}

// imagePath resolves a picture the panel asks for to a file in one of the two
// SDK trees, refusing anything outside them.
func (c *screenControl) imagePath(kind, name string) (string, error) {
	switch kind {
	case "builtin":
		clean := path.Clean("/" + name)[1:]
		if clean == "" || !strings.HasSuffix(clean, ".gif") {
			return "", errors.New("unknown builtin animation")
		}
		return filepath.Join(c.sdk, screenBuiltinGIFs, filepath.FromSlash(clean)), nil
	case "yandex":
		u, err := url.Parse(name)
		if err != nil || u.Scheme != "https" || u.Host == "" || !strings.HasSuffix(u.Path, ".gif") {
			return "", errors.New("unknown cloud animation")
		}
		// The SDK names cache files after the link with "/" replaced by ",".
		file := strings.ReplaceAll(u.Scheme+"://"+u.Host+u.Path, "/", ",")
		matches, _ := filepath.Glob(filepath.Join(c.sdk, screenGIFCache, "*", file))
		if len(matches) == 0 {
			return "", errors.New("the speaker has not downloaded this animation yet")
		}
		return matches[len(matches)-1], nil
	}
	return "", errors.New("animation kind is builtin or yandex")
}

type screenFrame struct {
	MS int    `json:"ms"`
	PX string `json:"px"` // base64 of w*h grey levels, row-major
}

type screenAnimation struct {
	W       int           `json:"w"`
	H       int           `json:"h"`
	Frames  []screenFrame `json:"frames"`
	Trimmed int           `json:"trimmed,omitzero"` // frames left out of an uploaded picture
}

// decodeScreenGIF flattens a GIF into grey frames the panel can draw.
func decodeScreenGIF(raw []byte) (screenAnimation, error) {
	g, err := gif.DecodeAll(bytes.NewReader(raw))
	if err != nil {
		return screenAnimation{}, err
	}
	w, h := g.Config.Width, g.Config.Height
	if w <= 0 || h <= 0 || w*h > 4096 || len(g.Image) > 1200 {
		return screenAnimation{}, errors.New("not a screen animation")
	}
	canvas := image.NewRGBA(image.Rect(0, 0, w, h))
	result := screenAnimation{W: w, H: h}
	for i, frame := range g.Image {
		draw.Draw(canvas, frame.Bounds(), frame, frame.Bounds().Min, draw.Over)
		px := make([]byte, w*h)
		for y := range h {
			for x := range w {
				p := canvas.RGBAAt(x, y)
				px[y*w+x] = uint8((int(p.R)*30 + int(p.G)*59 + int(p.B)*11) / 100)
			}
		}
		ms := 20
		if i < len(g.Delay) && g.Delay[i] > 0 {
			ms = g.Delay[i] * 10
		}
		result.Frames = append(result.Frames, screenFrame{MS: ms, PX: base64.StdEncoding.EncodeToString(px)})
		if i < len(g.Disposal) && g.Disposal[i] == gif.DisposalBackground {
			draw.Draw(canvas, frame.Bounds(), image.Transparent, image.Point{}, draw.Src)
		}
	}
	return result, nil
}

// decodeScreenImage turns an uploaded PNG, JPEG or GIF into screen frames:
// grey, 25×16, transparent parts dark. A picture up to 25×16 keeps its dots
// and is centred; a bigger one is shrunk to fit whole.
func decodeScreenImage(raw []byte) (screenAnimation, error) {
	result := screenAnimation{W: 25, H: 16}
	if bytes.HasPrefix(raw, []byte("GIF8")) {
		g, err := gif.DecodeAll(bytes.NewReader(raw))
		if err != nil {
			return result, fmt.Errorf("picture is not readable: %w", err)
		}
		w, h := g.Config.Width, g.Config.Height
		if w <= 0 || h <= 0 || w*h > 4<<20 || w*h*min(len(g.Image), screenFramesMax) > 100<<20 {
			return result, errors.New("picture is too big")
		}
		canvas := image.NewRGBA(image.Rect(0, 0, w, h))
		for i, frame := range g.Image {
			if i == screenFramesMax {
				result.Trimmed = len(g.Image) - i
				break
			}
			var previous *image.RGBA
			if i < len(g.Disposal) && g.Disposal[i] == gif.DisposalPrevious {
				previous = image.NewRGBA(canvas.Bounds())
				copy(previous.Pix, canvas.Pix)
			}
			draw.Draw(canvas, frame.Bounds(), frame, frame.Bounds().Min, draw.Over)
			ms := 100
			if i < len(g.Delay) && g.Delay[i] > 0 {
				ms = max(20, g.Delay[i]*10)
			}
			result.Frames = append(result.Frames, screenFrame{MS: ms, PX: base64.StdEncoding.EncodeToString(screenFit(canvas))})
			switch {
			case previous != nil:
				canvas = previous
			case i < len(g.Disposal) && g.Disposal[i] == gif.DisposalBackground:
				draw.Draw(canvas, frame.Bounds(), image.Transparent, image.Point{}, draw.Src)
			}
		}
		return result, nil
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return result, errors.New("picture is not PNG, JPEG or GIF")
	}
	if config.Width*config.Height > 16<<20 {
		return result, errors.New("picture is too big")
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return result, fmt.Errorf("picture is not readable: %w", err)
	}
	result.Frames = []screenFrame{{MS: 1000, PX: base64.StdEncoding.EncodeToString(screenFit(img))}}
	return result, nil
}

// screenFit shrinks a picture onto the 25×16 grid, averaging the source dots
// under each screen dot.
func screenFit(img image.Image) []byte {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	scale := 1.0
	if w > 25 || h > 16 {
		scale = min(25/float64(w), 16/float64(h))
	}
	tw, th := max(1, int(float64(w)*scale+0.5)), max(1, int(float64(h)*scale+0.5))
	ox, oy := (25-tw)/2, (16-th)/2
	px := make([]byte, screenPixels)
	for ty := range th {
		y0 := int(float64(ty) / scale)
		y1 := max(y0+1, min(h, int(float64(ty+1)/scale+0.999)))
		for tx := range tw {
			x0 := int(float64(tx) / scale)
			x1 := max(x0+1, min(w, int(float64(tx+1)/scale+0.999)))
			var sum, n uint64
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					// Colours are premultiplied, so a see-through dot counts as dark.
					r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
					sum += (uint64(r)*30 + uint64(g)*59 + uint64(bl)*11) / 100
					n++
				}
			}
			px[(oy+ty)*25+ox+tx] = uint8(sum / n >> 8)
		}
	}
	return px
}

// readScreenJSON is readDiagnosticJSON with room for screen frames.
func readScreenJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		writeDiagnosticError(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return false
	}
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(20 * time.Second))
	defer controller.SetReadDeadline(time.Time{})
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, screenBodyMax))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		writeDiagnosticError(w, http.StatusRequestEntityTooLarge, "Too many frames in one save, save screens one by one")
		return false
	}
	if err != nil || len(data) == 0 || json.Unmarshal(data, target, json.RejectUnknownMembers(true)) != nil {
		writeDiagnosticError(w, http.StatusBadRequest, "Invalid JSON request or unknown fields")
		return false
	}
	return true
}

func (c *screenControl) animation(kind, name string) (screenAnimation, error) {
	file, err := c.imagePath(kind, name)
	if err != nil {
		return screenAnimation{}, err
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return screenAnimation{}, fmt.Errorf("animation unavailable: %w", err)
	}
	return decodeScreenGIF(raw)
}

// renderClock asks screen-painter to draw one second of a clock face, so the
// panel shows exactly what the speaker will.
func (c *screenControl) renderClock(ctx context.Context, clock screenClock, level int, at time.Time) (screenAnimation, error) {
	clock, err := clock.normalize()
	if err != nil {
		return screenAnimation{}, err
	}
	if level < 1 || level > 100 {
		level = 100
	}
	if !c.exists(screenBinaryFile) {
		return screenAnimation{}, errors.New("screen-painter is not installed")
	}
	settings, _ := json.Marshal(clock)
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.path(screenBinaryFile), "-render-json", string(settings), "-at", at.Format(time.RFC3339), "-level", fmt.Sprint(level))
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return screenAnimation{}, fmt.Errorf("clock render failed: %v %s", err, strings.TrimSpace(stderr.String()))
	}
	var result screenAnimation
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &result); err != nil {
		return screenAnimation{}, fmt.Errorf("clock render returned bad data: %w", err)
	}
	return result, nil
}

func (c *screenControl) register(register func(string, http.HandlerFunc)) {
	register("GET /diagnostics/api/screen", func(w http.ResponseWriter, r *http.Request) {
		value, err := c.state()
		writeDiagnosticResult(w, value, err)
	})
	register("POST /diagnostics/api/screen", func(w http.ResponseWriter, r *http.Request) {
		var request screenSave
		if !readScreenJSON(w, r, &request) {
			return
		}
		value, err := c.save(request)
		if err == nil {
			c.enforce("save")
			c.kick()
			value["switch"] = c.switchState()
		}
		writeDiagnosticResult(w, value, err)
	})
	register("POST /diagnostics/api/screen/preview", func(w http.ResponseWriter, r *http.Request) {
		var request screenPreview
		if !readScreenJSON(w, r, &request) {
			return
		}
		err := c.preview(request)
		writeDiagnosticResult(w, map[string]string{"status": "shown"}, err)
	})
	register("POST /diagnostics/api/screen/painter", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Run bool `json:"run"`
		}
		if !readDiagnosticJSON(w, r, &request) {
			return
		}
		value, err := c.setRunning(request.Run)
		writeDiagnosticResult(w, value, err)
	})
	register("POST /diagnostics/api/screen/yandex", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Enabled bool `json:"enabled"`
		}
		if !readDiagnosticJSON(w, r, &request) {
			return
		}
		value, err := c.setYandexScreen(request.Enabled)
		writeDiagnosticResult(w, value, err)
	})
	register("GET /diagnostics/api/screen/item", func(w http.ResponseWriter, r *http.Request) {
		value, err := c.screenItemByID(r.URL.Query().Get("id"))
		writeDiagnosticResult(w, value, err)
	})
	register("POST /diagnostics/api/screen/import", func(w http.ResponseWriter, r *http.Request) {
		contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if !slices.Contains([]string{"image/png", "image/gif", "image/jpeg", "application/octet-stream"}, contentType) {
			writeDiagnosticError(w, http.StatusUnsupportedMediaType, "Upload a PNG, JPEG or GIF picture")
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, screenImportMax))
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			writeDiagnosticError(w, http.StatusRequestEntityTooLarge, "Picture is larger than 8 MiB")
			return
		}
		if err != nil {
			writeDiagnosticError(w, http.StatusBadRequest, "Picture upload failed")
			return
		}
		value, err := decodeScreenImage(data)
		writeDiagnosticResult(w, value, err)
	})
	register("POST /diagnostics/api/screen/draw", func(w http.ResponseWriter, r *http.Request) {
		var request screenDrawRequest
		if !readDiagnosticJSON(w, r, &request) {
			return
		}
		err := c.sendDraw(request)
		writeDiagnosticResult(w, map[string]string{"status": "sent"}, err)
	})
	register("GET /diagnostics/api/screen/animation", func(w http.ResponseWriter, r *http.Request) {
		value, err := c.animation(r.URL.Query().Get("kind"), r.URL.Query().Get("name"))
		writeDiagnosticResult(w, value, err)
	})
	register("POST /diagnostics/api/screen/clock", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Clock screenClock `json:"clock"`
			Level int         `json:"level"`
		}
		if !readDiagnosticJSON(w, r, &request) {
			return
		}
		value, err := c.renderClock(r.Context(), request.Clock, request.Level, time.Now())
		writeDiagnosticResult(w, value, err)
	})
}

// gifHandler serves <dir>/screen-gifs/*.gif so the SDK can fetch pictures
// made by Bridge from the loopback media port.
func (c *screenControl) gifHandler() http.Handler {
	return http.StripPrefix("/screen-gif/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := path.Clean("/" + r.URL.Path)[1:]
		if name == "" || strings.Contains(name, "/") || !strings.HasSuffix(name, ".gif") {
			http.NotFound(w, r)
			return
		}
		slog.Info("screen_gif_fetch", "name", name, "agent", r.UserAgent())
		if m := screenVersioned.FindStringSubmatch(name); m != nil {
			name = m[1] + ".gif" // live-0.v<stamp>.gif is the file live-0.gif
		}
		w.Header().Set("Content-Type", "image/gif")
		http.ServeFile(w, r, filepath.Join(c.dir, "screen-gifs", name))
	}))
}
