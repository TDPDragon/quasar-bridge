package main

import (
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

//go:embed diagnostics_ring.js
var ringJS string

// The LED ring of the Station Max is driven by led-painter, a separate process
// kept alive by watchdog.sh. Bridge only edits its rules file and passes
// preview requests; led-painter rereads the file by itself, so nothing here
// needs a restart. File names are fixed and live next to the Bridge config.
const (
	ringRulesFile   = "led.json"
	ringPreviewFile = "led-preview.json"
	ringStatusFile  = "led-status.json"
	ringBinaryFile  = "led-painter"
	ringLockFile    = "led-painter.lock"
	ringStopFile    = "led-painter.disabled"
	ringDefaultTint = "#0BDA51"
)

type ringScene struct {
	Effect  string `json:"effect"`
	Color   string `json:"color,omitzero"`
	Level   int    `json:"level,omitzero"`
	SpeedMS int    `json:"speed_ms,omitzero"`
}

type ringFlash struct {
	Effect  string `json:"effect"`
	Color   string `json:"color,omitzero"`
	Level   int    `json:"level,omitzero"`
	Count   int    `json:"count,omitzero"`
	SpeedMS int    `json:"speed_ms,omitzero"`
}

type ringConfig struct {
	Enabled    bool                 `json:"enabled"`
	Brightness int                  `json:"brightness"`
	Scenes     map[string]ringScene `json:"scenes"`
	Flashes    map[string]ringFlash `json:"flashes"`
	Personas   map[string]string    `json:"personas"`
}

type ringPreview struct {
	Scene   *ringScene `json:"scene,omitzero"`
	Flash   *ringFlash `json:"flash,omitzero"`
	Seconds int        `json:"seconds,omitzero"`
}

var (
	ringSceneNames = []string{"idle", "alice_active", "llm_thinking", "llm_speaking", "llm_followup"}
	ringEventNames = []string{"llm_error", "tool_call", "music_start", "whisper", "bridge_start"}
	ringEffects    = map[string]bool{"alice": true, "recolor": true, "solid": true, "breathe": true, "spin": true, "off": true}
	ringColor      = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
)

// ringDefaults reproduces what led-painter does without a rules file: the
// local model's turn mirrors Alice's animation in malachite, everything else
// stays with Alice.
func ringDefaults() ringConfig {
	llm := ringScene{Effect: "recolor", Color: ringDefaultTint, Level: 100}
	cfg := ringConfig{Enabled: true, Brightness: 100, Scenes: map[string]ringScene{}, Flashes: map[string]ringFlash{}, Personas: map[string]string{}}
	for _, name := range ringSceneNames {
		cfg.Scenes[name] = ringScene{Effect: "alice"}
	}
	for _, name := range []string{"llm_thinking", "llm_speaking", "llm_followup"} {
		cfg.Scenes[name] = llm
	}
	for _, name := range ringEventNames {
		cfg.Flashes[name] = ringFlash{Effect: "none"}
	}
	return cfg
}

func ringCheckColor(what, color string) error {
	if !ringColor.MatchString(color) {
		return fmt.Errorf("%s: colour must look like #RRGGBB", what)
	}
	return nil
}

func (s ringScene) normalize(name string) (ringScene, error) {
	if !ringEffects[s.Effect] {
		return s, fmt.Errorf("scene %s: unknown effect %q", name, s.Effect)
	}
	if name == "idle" && s.Effect == "recolor" {
		return s, errors.New("scene idle: there is no Alice animation to recolour while the speaker is silent")
	}
	if s.Effect == "alice" || s.Effect == "off" {
		return ringScene{Effect: s.Effect}, nil
	}
	if err := ringCheckColor("scene "+name, s.Color); err != nil {
		return s, err
	}
	if s.Level == 0 {
		s.Level = 100
	}
	if s.Level < 1 || s.Level > 100 {
		return s, fmt.Errorf("scene %s: level must be 1 to 100", name)
	}
	if s.Effect != "breathe" && s.Effect != "spin" {
		s.SpeedMS = 0
		return s, nil
	}
	if s.SpeedMS == 0 {
		s.SpeedMS = 3000
	}
	if s.SpeedMS < 200 || s.SpeedMS > 20000 {
		return s, fmt.Errorf("scene %s: speed must be 200 to 20000 ms", name)
	}
	return s, nil
}

func (f ringFlash) normalize(name string) (ringFlash, error) {
	switch f.Effect {
	case "", "none":
		// Keep the colour and timing so switching the flash back on restores them.
		f.Effect = "none"
		if f.Color != "" && !ringColor.MatchString(f.Color) {
			f.Color = ""
		}
	case "flash":
		if err := ringCheckColor("event "+name, f.Color); err != nil {
			return f, err
		}
	default:
		return f, fmt.Errorf("event %s: unknown effect %q", name, f.Effect)
	}
	if f.Level == 0 {
		f.Level = 100
	}
	if f.Count == 0 {
		f.Count = 2
	}
	if f.SpeedMS == 0 {
		f.SpeedMS = 350
	}
	if f.Level < 1 || f.Level > 100 {
		return f, fmt.Errorf("event %s: level must be 1 to 100", name)
	}
	if f.Count < 1 || f.Count > 10 {
		return f, fmt.Errorf("event %s: count must be 1 to 10", name)
	}
	if f.SpeedMS < 100 || f.SpeedMS > 3000 {
		return f, fmt.Errorf("event %s: speed must be 100 to 3000 ms", name)
	}
	return f, nil
}

// normalize validates rules from the panel or the file and fills the gaps with
// defaults, so led-painter and the panel always see every scene and event.
func (c ringConfig) normalize() (ringConfig, error) {
	out := ringDefaults()
	out.Enabled = c.Enabled
	if c.Brightness != 0 {
		out.Brightness = c.Brightness
	}
	if out.Brightness < 1 || out.Brightness > 100 {
		return out, errors.New("brightness must be 1 to 100")
	}
	for name, scene := range c.Scenes {
		if _, known := out.Scenes[name]; !known {
			return out, fmt.Errorf("unknown scene %q", name)
		}
		scene, err := scene.normalize(name)
		if err != nil {
			return out, err
		}
		out.Scenes[name] = scene
	}
	for name, flash := range c.Flashes {
		if _, known := out.Flashes[name]; !known {
			return out, fmt.Errorf("unknown event %q", name)
		}
		flash, err := flash.normalize(name)
		if err != nil {
			return out, err
		}
		out.Flashes[name] = flash
	}
	if len(c.Personas) > 32 {
		return out, errors.New("at most 32 per-rule colours")
	}
	for rule, color := range c.Personas {
		if rule == "" || len(rule) > 96 {
			return out, errors.New("per-rule colour needs a routing rule name of 1 to 96 bytes")
		}
		if err := ringCheckColor("rule "+rule, color); err != nil {
			return out, err
		}
		out.Personas[rule] = color
	}
	return out, nil
}

type ringControl struct {
	mu  sync.Mutex
	dir string
}

// newRingControl keeps the ring files next to the Bridge config, where
// watchdog.sh starts led-painter.
func newRingControl(configPath string) *ringControl {
	dir := os.Getenv("QUASAR_LED_DIR")
	if dir == "" {
		dir = filepath.Dir(configPath)
	}
	return &ringControl{dir: dir}
}

func (c *ringControl) path(name string) string { return filepath.Join(c.dir, name) }

func (c *ringControl) exists(name string) bool {
	_, err := os.Stat(c.path(name))
	return err == nil
}

// load returns the saved rules, or the defaults when nothing was saved yet.
func (c *ringControl) load() (cfg ringConfig, saved bool, err error) {
	raw, err := os.ReadFile(c.path(ringRulesFile))
	if errors.Is(err, os.ErrNotExist) {
		return ringDefaults(), false, nil
	}
	if err != nil {
		return ringDefaults(), false, err
	}
	file := ringConfig{Enabled: true}
	if err := json.Unmarshal(raw, &file); err != nil {
		return ringDefaults(), true, fmt.Errorf("saved ring rules are damaged: %w", err)
	}
	cfg, err = file.normalize()
	return cfg, true, err
}

func (c *ringControl) write(name string, value any) error {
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

// painter describes the led-painter process without touching the ring.
func (c *ringControl) painter() map[string]any {
	state := map[string]any{
		"installed": c.exists(ringBinaryFile),
		"running":   ringLocked(c.path(ringLockFile)),
		"stopped":   c.exists(ringStopFile),
	}
	// led-painter older than v5 writes no status file and ignores the rules.
	raw, err := os.ReadFile(c.path(ringStatusFile))
	if err != nil {
		return state
	}
	var status struct {
		Version     string `json:"version"`
		Scene       string `json:"scene"`
		Rule        string `json:"rule"`
		ConfigError string `json:"config_error"`
		Updated     string `json:"updated"`
	}
	if json.Unmarshal(raw, &status) == nil && state["running"] == true {
		state["version"], state["scene"], state["rule"] = status.Version, status.Scene, status.Rule
		state["config_error"], state["updated"] = status.ConfigError, status.Updated
	}
	return state
}

func (c *ringControl) state() (map[string]any, error) {
	cfg, saved, err := c.load()
	result := map[string]any{"config": cfg, "defaults": ringDefaults(), "saved": saved, "painter": c.painter()}
	if err != nil {
		// Show the defaults and say why, so the panel can still overwrite a damaged file.
		result["load_error"] = err.Error()
	}
	return result, nil
}

func (c *ringControl) save(cfg ringConfig) (map[string]any, error) {
	cfg, err := cfg.normalize()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.write(ringRulesFile, cfg); err != nil {
		return nil, fmt.Errorf("ring rules unavailable: %w", err)
	}
	slog.Info("ring_rules_saved", "enabled", cfg.Enabled, "brightness", cfg.Brightness, "personas", len(cfg.Personas))
	return c.state()
}

func (c *ringControl) preview(request ringPreview) error {
	if request.Scene == nil && request.Flash == nil {
		return errors.New("preview needs a scene or an event")
	}
	if request.Seconds == 0 {
		request.Seconds = 4
	}
	if request.Seconds < 1 || request.Seconds > 15 {
		return errors.New("preview lasts 1 to 15 seconds")
	}
	if request.Scene != nil {
		// Alice may be silent right now, so her animation cannot be previewed.
		name := "llm_speaking"
		if request.Scene.Effect == "alice" {
			return errors.New("this scene is left to Alice, there is nothing to preview")
		}
		scene, err := request.Scene.normalize(name)
		if err != nil {
			return err
		}
		request.Scene, request.Flash = &scene, nil
	} else {
		flash, err := request.Flash.normalize("preview")
		if err != nil {
			return err
		}
		if flash.Effect != "flash" {
			return errors.New("this event has no flash to preview")
		}
		request.Flash = &flash
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !ringLocked(c.path(ringLockFile)) {
		return errors.New("led-painter is not running, the ring preview is unavailable")
	}
	if err := c.write(ringPreviewFile, request); err != nil {
		return fmt.Errorf("ring preview unavailable: %w", err)
	}
	return nil
}

// setRunning flips the switch watchdog.sh reads every ten seconds: with the
// stop file present it ends led-painter, which hands the ring back to Alice.
func (c *ringControl) setRunning(run bool) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if run {
		if err := os.Remove(c.path(ringStopFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("ring switch unavailable: %w", err)
		}
	} else if err := os.WriteFile(c.path(ringStopFile), []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
		return nil, fmt.Errorf("ring switch unavailable: %w", err)
	}
	slog.Info("ring_painter_switch", "run", run)
	return c.state()
}

func (c *ringControl) register(register func(string, http.HandlerFunc)) {
	register("GET /diagnostics/api/ring", func(w http.ResponseWriter, r *http.Request) {
		value, err := c.state()
		writeDiagnosticResult(w, value, err)
	})
	register("POST /diagnostics/api/ring", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Config ringConfig `json:"config"`
		}
		if !readDiagnosticJSON(w, r, &request) {
			return
		}
		value, err := c.save(request.Config)
		writeDiagnosticResult(w, value, err)
	})
	register("POST /diagnostics/api/ring/preview", func(w http.ResponseWriter, r *http.Request) {
		var request ringPreview
		if !readDiagnosticJSON(w, r, &request) {
			return
		}
		err := c.preview(request)
		writeDiagnosticResult(w, map[string]string{"status": "shown"}, err)
	})
	register("POST /diagnostics/api/ring/painter", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Run bool `json:"run"`
		}
		if !readDiagnosticJSON(w, r, &request) {
			return
		}
		value, err := c.setRunning(request.Run)
		writeDiagnosticResult(w, value, err)
	})
}
