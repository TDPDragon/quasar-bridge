package main

import (
	_ "embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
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

// ringVersion is the rules format led-painter v6 reads: a look is colour
// (gradient stops) × shape × motion. Version 1 had one named effect per scene.
const ringVersion = 2

type ringStop struct {
	At    float64 `json:"at"` // place on the ring or in the colour cycle, 0..1
	Color string  `json:"color"`
}

type ringRotate struct {
	On       bool `json:"on"`
	PeriodMS int  `json:"period_ms"`
	Dir      int  `json:"dir"` // 1 clockwise, -1 counter-clockwise
}

type ringBreathe struct {
	On       bool `json:"on"`
	PeriodMS int  `json:"period_ms"`
	Depth    int  `json:"depth"`
}

type ringSparkle struct {
	On     bool `json:"on"`
	Amount int  `json:"amount"`
}

// ringScene always carries a whole look, even while the scene is left to
// Alice, so handing the scene back to led-painter restores what was set up.
type ringScene struct {
	Owner   string      `json:"owner"` // alice | mine | off
	Colors  []ringStop  `json:"colors"`
	Spread  string      `json:"spread"` // ring | time
	CycleMS int         `json:"cycle_ms"`
	Shape   string      `json:"shape"` // full | comet | arc | alice
	Count   int         `json:"count"`
	Size    int         `json:"size"` // tail or arc length, % of the ring
	Rotate  ringRotate  `json:"rotate"`
	Breathe ringBreathe `json:"breathe"`
	Sparkle ringSparkle `json:"sparkle"`
	Level   int         `json:"level"`
}

type ringEvent struct {
	On     bool   `json:"on"`
	Effect string `json:"effect"` // flash | sweep | ripple
	Color  string `json:"color"`
	Level  int    `json:"level"`
}

type ringPersona struct {
	Colors []ringStop `json:"colors"`
}

type ringPreset struct {
	Name string    `json:"name"`
	Look ringScene `json:"look"`
}

type ringConfig struct {
	Version    int                    `json:"version"`
	Enabled    bool                   `json:"enabled"`
	Brightness int                    `json:"brightness"`
	FadeMS     int                    `json:"fade_ms"`
	Gamma      bool                   `json:"gamma"`
	Offset     int                    `json:"offset"`
	Mirror     bool                   `json:"mirror"`
	Scenes     map[string]ringScene   `json:"scenes"`
	Events     map[string]ringEvent   `json:"events"`
	Personas   map[string]ringPersona `json:"personas"`
	Presets    []ringPreset           `json:"presets"`
}

// ringPreview carries unsaved edits to the ring: brightness, gamma and wiring
// travel with the look because the panel previews them before saving.
type ringPreview struct {
	Scene      *ringScene `json:"scene,omitzero"`
	Event      *ringEvent `json:"event,omitzero"`
	Seconds    int        `json:"seconds,omitzero"`
	Brightness int        `json:"brightness,omitzero"`
	Gamma      bool       `json:"gamma,omitzero"`
	Offset     int        `json:"offset,omitzero"`
	Mirror     bool       `json:"mirror,omitzero"`
	Stop       bool       `json:"stop,omitzero"`
}

var (
	ringSceneNames = []string{"idle", "alice_active", "llm_thinking", "llm_speaking", "llm_followup", "screen_clock"}
	ringEventNames = []string{"llm_error", "tool_call", "music_start", "whisper", "bridge_start"}
	ringColor      = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
)

func ringLook(owner, shape string) ringScene {
	return ringScene{
		Owner: owner, Colors: []ringStop{{Color: ringDefaultTint}}, Spread: "ring", CycleMS: 6000,
		Shape: shape, Count: 1, Size: 35,
		Rotate: ringRotate{PeriodMS: 3000, Dir: 1}, Breathe: ringBreathe{PeriodMS: 3000, Depth: 80},
		Sparkle: ringSparkle{Amount: 50}, Level: 100,
	}
}

// ringDefaults reproduces what led-painter does without a rules file: the
// local model's turn mirrors Alice's animation in malachite, everything else
// stays with Alice and no event flashes.
func ringDefaults() ringConfig {
	return ringConfig{
		Version: ringVersion, Enabled: true, Brightness: 100, FadeMS: 320,
		Scenes: map[string]ringScene{
			"idle": ringLook("alice", "full"), "alice_active": ringLook("alice", "alice"),
			"llm_thinking": ringLook("mine", "alice"), "llm_speaking": ringLook("mine", "alice"), "llm_followup": ringLook("mine", "alice"),
			// While our endless picture plays the SDK breathes the ring as if
			// Alice were talking; led-painter v7 darkens it by default.
			"screen_clock": ringLook("off", "full"),
		},
		Events: map[string]ringEvent{
			"llm_error":    {Effect: "flash", Color: "#FF3B30", Level: 100},
			"tool_call":    {Effect: "sweep", Color: "#5AC8FA", Level: 100},
			"music_start":  {Effect: "ripple", Color: "#FF2D92", Level: 100},
			"whisper":      {Effect: "flash", Color: "#8E8E93", Level: 100},
			"bridge_start": {Effect: "ripple", Color: ringDefaultTint, Level: 100},
		},
		Personas: map[string]ringPersona{},
		Presets:  []ringPreset{},
	}
}

// ringRange fills a missing number with its default and checks the rest.
func ringRange(what string, value *int, low, high, fallback int) error {
	if *value == 0 {
		*value = fallback
	}
	if *value < low || *value > high {
		return fmt.Errorf("%s must be %d to %d", what, low, high)
	}
	return nil
}

func ringStops(what string, stops []ringStop) ([]ringStop, error) {
	if len(stops) == 0 {
		return []ringStop{{Color: ringDefaultTint}}, nil
	}
	if len(stops) > 8 {
		return nil, fmt.Errorf("%s: at most 8 gradient colours", what)
	}
	out := make([]ringStop, len(stops))
	for i, stop := range stops {
		if !ringColor.MatchString(stop.Color) {
			return nil, fmt.Errorf("%s: colour must look like #RRGGBB", what)
		}
		if !(stop.At >= 0 && stop.At <= 1) {
			return nil, fmt.Errorf("%s: a gradient colour sits at 0 to 1", what)
		}
		out[i] = ringStop{At: math.Round(stop.At*1000) / 1000, Color: strings.ToUpper(stop.Color)}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out, nil
}

func (s ringScene) normalize(name string) (ringScene, error) {
	what := "scene " + name
	switch s.Owner {
	case "":
		s.Owner = "alice"
	case "alice", "mine", "off":
	default:
		return s, fmt.Errorf("%s: unknown owner %q", what, s.Owner)
	}
	var err error
	if s.Colors, err = ringStops(what, s.Colors); err != nil {
		return s, err
	}
	switch s.Spread {
	case "":
		s.Spread = "ring"
	case "ring", "time":
	default:
		return s, fmt.Errorf("%s: unknown colour spread %q", what, s.Spread)
	}
	switch s.Shape {
	case "":
		s.Shape = "full"
	case "full", "comet", "arc", "alice":
	default:
		return s, fmt.Errorf("%s: unknown shape %q", what, s.Shape)
	}
	if name == "idle" && s.Shape == "alice" {
		if s.Owner == "mine" {
			return s, errors.New("scene idle: there is no Alice animation to recolour while the speaker is silent")
		}
		s.Shape = "full"
	}
	if s.Rotate.Dir == 0 {
		s.Rotate.Dir = 1
	}
	if s.Rotate.Dir != 1 && s.Rotate.Dir != -1 {
		return s, fmt.Errorf("%s: rotation direction is 1 or -1", what)
	}
	for _, check := range []struct {
		what               string
		value              *int
		low, high, initial int
	}{
		{"colour cycle", &s.CycleMS, 500, 60000, 6000},
		{"count", &s.Count, 1, 6, 1},
		{"size", &s.Size, 5, 100, 35},
		{"rotation period", &s.Rotate.PeriodMS, 300, 30000, 3000},
		{"breathing period", &s.Breathe.PeriodMS, 500, 20000, 3000},
		{"breathing depth", &s.Breathe.Depth, 10, 100, 80},
		{"sparkle amount", &s.Sparkle.Amount, 10, 100, 50},
		{"level", &s.Level, 1, 100, 100},
	} {
		if err := ringRange(what+": "+check.what, check.value, check.low, check.high, check.initial); err != nil {
			return s, err
		}
	}
	return s, nil
}

func (e ringEvent) normalize(name string) (ringEvent, error) {
	switch e.Effect {
	case "":
		e.Effect = "flash"
	case "flash", "sweep", "ripple":
	default:
		return e, fmt.Errorf("event %s: unknown effect %q", name, e.Effect)
	}
	if e.Color == "" {
		e.Color = "#FF3B30"
	}
	if !ringColor.MatchString(e.Color) {
		return e, fmt.Errorf("event %s: colour must look like #RRGGBB", name)
	}
	e.Color = strings.ToUpper(e.Color)
	return e, ringRange("event "+name+": level", &e.Level, 1, 100, 100)
}

// normalize validates rules from the panel or the file and fills the gaps with
// defaults, so led-painter and the panel always see every scene and event.
func (c ringConfig) normalize() (ringConfig, error) {
	out := ringDefaults()
	out.Enabled, out.Gamma, out.Mirror, out.FadeMS, out.Offset = c.Enabled, c.Gamma, c.Mirror, c.FadeMS, c.Offset
	if c.Brightness != 0 {
		out.Brightness = c.Brightness
	}
	if out.Brightness < 1 || out.Brightness > 100 {
		return out, errors.New("brightness must be 1 to 100")
	}
	if out.FadeMS < 0 || out.FadeMS > 2000 {
		return out, errors.New("fade must be 0 to 2000 ms")
	}
	if out.Offset < 0 || out.Offset > 23 {
		return out, errors.New("ring offset must be 0 to 23 segments")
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
	for name, event := range c.Events {
		if _, known := out.Events[name]; !known {
			return out, fmt.Errorf("unknown event %q", name)
		}
		event, err := event.normalize(name)
		if err != nil {
			return out, err
		}
		out.Events[name] = event
	}
	if len(c.Personas) > 32 {
		return out, errors.New("at most 32 per-rule colours")
	}
	for rule, persona := range c.Personas {
		if rule == "" || len(rule) > 96 {
			return out, errors.New("per-rule colours need a routing rule name of 1 to 96 bytes")
		}
		if len(persona.Colors) == 0 {
			return out, fmt.Errorf("rule %s: per-rule colours are empty", rule)
		}
		colors, err := ringStops("rule "+rule, persona.Colors)
		if err != nil {
			return out, err
		}
		out.Personas[rule] = ringPersona{Colors: colors}
	}
	if len(c.Presets) > 24 {
		return out, errors.New("at most 24 saved looks")
	}
	for _, preset := range c.Presets {
		preset.Name = strings.TrimSpace(preset.Name)
		if preset.Name == "" || utf8.RuneCountInString(preset.Name) > 40 {
			return out, errors.New("a saved look needs a name of 1 to 40 characters")
		}
		preset.Look.Owner = "mine"
		look, err := preset.Look.normalize("look " + preset.Name)
		if err != nil {
			return out, err
		}
		out.Presets = append(out.Presets, ringPreset{Name: preset.Name, Look: look})
	}
	return out, nil
}

// ringConfigV1 is the first rules format: one named effect per scene.
type ringConfigV1 struct {
	Enabled    bool `json:"enabled"`
	Brightness int  `json:"brightness"`
	Scenes     map[string]struct {
		Effect  string `json:"effect"`
		Color   string `json:"color"`
		Level   int    `json:"level"`
		SpeedMS int    `json:"speed_ms"`
	} `json:"scenes"`
	Flashes map[string]struct {
		Effect string `json:"effect"`
		Color  string `json:"color"`
		Level  int    `json:"level"`
	} `json:"flashes"`
	Personas map[string]string `json:"personas"`
}

// upgrade expresses version 1 rules as looks: the ring keeps doing what it did.
func (old ringConfigV1) upgrade() ringConfig {
	within := func(value, low, high, fallback int) int {
		if value < low || value > high {
			return fallback
		}
		return value
	}
	cfg := ringDefaults()
	cfg.Enabled, cfg.Brightness = old.Enabled, within(old.Brightness, 1, 100, 100)
	for name, was := range old.Scenes {
		scene, known := cfg.Scenes[name]
		if !known {
			continue
		}
		if ringColor.MatchString(was.Color) {
			scene.Colors = []ringStop{{Color: was.Color}}
		}
		scene.Owner, scene.Level = "mine", within(was.Level, 1, 100, 100)
		switch was.Effect {
		case "alice":
			scene.Owner = "alice"
		case "off":
			scene.Owner = "off"
		case "recolor":
			scene.Shape = "alice"
		case "solid":
			scene.Shape = "full"
		case "breathe":
			scene.Shape = "full"
			scene.Breathe = ringBreathe{On: true, PeriodMS: within(was.SpeedMS, 500, 20000, 3000), Depth: 88}
		case "spin":
			scene.Shape, scene.Count, scene.Size = "comet", 1, 33
			scene.Rotate = ringRotate{On: true, PeriodMS: within(was.SpeedMS, 300, 30000, 3000), Dir: 1}
		default:
			continue
		}
		cfg.Scenes[name] = scene
	}
	for name, was := range old.Flashes {
		event, known := cfg.Events[name]
		if !known {
			continue
		}
		event.On, event.Effect, event.Level = was.Effect == "flash", "flash", within(was.Level, 1, 100, 100)
		if ringColor.MatchString(was.Color) {
			event.Color = was.Color
		}
		cfg.Events[name] = event
	}
	for rule, color := range old.Personas {
		if rule != "" && len(rule) <= 96 && ringColor.MatchString(color) && len(cfg.Personas) < 32 {
			cfg.Personas[rule] = ringPersona{Colors: []ringStop{{Color: color}}}
		}
	}
	return cfg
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
	control := &ringControl{dir: dir}
	control.upgradeFile()
	return control
}

func (c *ringControl) path(name string) string { return filepath.Join(c.dir, name) }

func (c *ringControl) exists(name string) bool {
	_, err := os.Stat(c.path(name))
	return err == nil
}

// parseRingRules reads a rules file of any version. upgraded reports that the
// file is in an older format, which led-painter v6 does not read.
func parseRingRules(raw []byte) (cfg ringConfig, upgraded bool, err error) {
	var probe struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return ringDefaults(), false, fmt.Errorf("saved ring rules are damaged: %w", err)
	}
	switch {
	case probe.Version > ringVersion:
		return ringDefaults(), false, fmt.Errorf("saved ring rules are version %d, this Bridge reads up to %d", probe.Version, ringVersion)
	case probe.Version < ringVersion:
		old := ringConfigV1{Enabled: true}
		if err := json.Unmarshal(raw, &old); err != nil {
			return ringDefaults(), false, fmt.Errorf("saved ring rules are damaged: %w", err)
		}
		cfg, err = old.upgrade().normalize()
		return cfg, true, err
	}
	file := ringConfig{Enabled: true}
	if err := json.Unmarshal(raw, &file); err != nil {
		return ringDefaults(), false, fmt.Errorf("saved ring rules are damaged: %w", err)
	}
	cfg, err = file.normalize()
	return cfg, false, err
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
	cfg, _, err = parseRingRules(raw)
	return cfg, true, err
}

// upgradeFile rewrites rules saved by an older Bridge in the current format
// and keeps the original next to them.
func (c *ringControl) upgradeFile() {
	raw, err := os.ReadFile(c.path(ringRulesFile))
	if err != nil {
		return
	}
	cfg, upgraded, err := parseRingRules(raw)
	if !upgraded {
		return
	}
	if err == nil {
		if err = os.WriteFile(c.path(ringRulesFile+".v1"), raw, 0o644); err == nil {
			err = c.write(ringRulesFile, cfg)
		}
	}
	if err != nil {
		slog.Warn("ring_rules_upgrade_failed", "error", err)
		return
	}
	slog.Info("ring_rules_upgraded", "version", ringVersion)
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
	// led-painter older than v5 writes no status file; older than v6 does not read these rules.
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
	slog.Info("ring_rules_saved", "enabled", cfg.Enabled, "brightness", cfg.Brightness, "personas", len(cfg.Personas), "presets", len(cfg.Presets))
	return c.state()
}

func (c *ringControl) preview(request ringPreview) error {
	switch {
	case request.Stop:
		request = ringPreview{Stop: true}
	case request.Scene != nil:
		if request.Scene.Owner == "alice" {
			return errors.New("this scene is left to Alice, there is nothing to preview")
		}
		scene, err := request.Scene.normalize("preview")
		if err != nil {
			return err
		}
		request.Scene, request.Event = &scene, nil
	case request.Event != nil:
		event, err := request.Event.normalize("preview")
		if err != nil {
			return err
		}
		event.On = true
		request.Event = &event
	default:
		return errors.New("preview needs a scene or an event")
	}
	if !request.Stop {
		if err := ringRange("preview seconds", &request.Seconds, 1, 30, 5); err != nil {
			return err
		}
		if request.Brightness < 0 || request.Brightness > 100 || request.Offset < 0 || request.Offset > 23 {
			return errors.New("preview brightness is 1 to 100 and ring offset 0 to 23")
		}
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
