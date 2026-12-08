package main

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRingRulesNormalize(t *testing.T) {
	cfg, err := ringConfig{Enabled: true, FadeMS: 500,
		Scenes:  map[string]ringScene{"llm_thinking": {Owner: "mine", Shape: "comet", Colors: []ringStop{{At: 0.5, Color: "#ff8800"}, {At: 0, Color: "#FF0000"}}, Rotate: ringRotate{On: true}}},
		Events:  map[string]ringEvent{"llm_error": {On: true, Effect: "ripple", Color: "#ff0000"}},
		Presets: []ringPreset{{Name: " Закат ", Look: ringScene{Shape: "full", Colors: []ringStop{{Color: "#FF5E3A"}}}}},
	}.normalize()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Version != ringVersion || cfg.Brightness != 100 || cfg.FadeMS != 500 || len(cfg.Scenes) != len(ringSceneNames) || len(cfg.Events) != len(ringEventNames) {
		t.Fatalf("defaults not filled: %+v", cfg)
	}
	got := cfg.Scenes["llm_thinking"]
	if got.Level != 100 || got.Count != 1 || got.Size != 35 || got.Rotate.PeriodMS != 3000 || got.Rotate.Dir != 1 || got.Spread != "ring" {
		t.Fatalf("look defaults: %+v", got)
	}
	if len(got.Colors) != 2 || got.Colors[0].Color != "#FF0000" || got.Colors[1].Color != "#FF8800" {
		t.Fatalf("gradient is not sorted and upper-cased: %+v", got.Colors)
	}
	if event := cfg.Events["llm_error"]; !event.On || event.Effect != "ripple" || event.Level != 100 || event.Color != "#FF0000" {
		t.Fatalf("event: %+v", event)
	}
	if cfg.Events["tool_call"].On || cfg.Scenes["idle"].Owner != "alice" || cfg.Scenes["llm_speaking"].Shape != "alice" {
		t.Fatalf("untouched rules must keep their defaults: %+v", cfg)
	}
	if len(cfg.Presets) != 1 || cfg.Presets[0].Name != "Закат" || cfg.Presets[0].Look.Owner != "mine" {
		t.Fatalf("presets: %+v", cfg.Presets)
	}
	many := make([]ringStop, 9)
	for i := range many {
		many[i] = ringStop{At: float64(i) / 10, Color: "#FFFFFF"}
	}
	for name, bad := range map[string]ringConfig{
		"owner":      {Scenes: map[string]ringScene{"idle": {Owner: "disco"}}},
		"idle":       {Scenes: map[string]ringScene{"idle": {Owner: "mine", Shape: "alice"}}},
		"colour":     {Scenes: map[string]ringScene{"llm_speaking": {Owner: "mine", Colors: []ringStop{{Color: "red"}}}}},
		"place":      {Scenes: map[string]ringScene{"llm_speaking": {Owner: "mine", Colors: []ringStop{{At: 1.5, Color: "#FFFFFF"}}}}},
		"stops":      {Scenes: map[string]ringScene{"llm_speaking": {Owner: "mine", Colors: many}}},
		"shape":      {Scenes: map[string]ringScene{"llm_speaking": {Owner: "mine", Shape: "cube"}}},
		"size":       {Scenes: map[string]ringScene{"llm_speaking": {Owner: "mine", Size: 300}}},
		"scene":      {Scenes: map[string]ringScene{"party": {Owner: "off"}}},
		"event":      {Events: map[string]ringEvent{"llm_error": {Effect: "boom"}}},
		"brightness": {Brightness: 140},
		"fade":       {FadeMS: 9000},
		"offset":     {Offset: 24},
		"persona":    {Personas: map[string]ringPersona{"ask_llm": {Colors: []ringStop{{Color: "green"}}}}},
		"preset":     {Presets: []ringPreset{{Name: " "}}},
	} {
		if _, err := bad.normalize(); err == nil {
			t.Errorf("%s: invalid rules were accepted", name)
		}
	}
}

func TestRingRulesUpgradeFromVersion1(t *testing.T) {
	dir := t.TempDir()
	old := `{"enabled":true,"brightness":60,"scenes":{"idle":{"effect":"alice"},"alice_active":{"effect":"off"},
"llm_thinking":{"effect":"spin","color":"#FF8800","level":80,"speed_ms":1500},"llm_speaking":{"effect":"recolor","color":"#0BDA51","level":100},
"llm_followup":{"effect":"breathe","color":"#3366FF","speed_ms":2500}},
"flashes":{"llm_error":{"effect":"flash","color":"#FF0000","count":3,"speed_ms":300},"tool_call":{"effect":"none","color":"#00FF00"}},
"personas":{"ask_llm":"#3366FF"}}`
	if err := os.WriteFile(filepath.Join(dir, ringRulesFile), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUASAR_LED_DIR", dir)
	control := newRingControl("/nowhere/config.json")
	kept, err := os.ReadFile(filepath.Join(dir, ringRulesFile+".v1"))
	if err != nil || string(kept) != old {
		t.Fatalf("the version 1 file must be kept: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, ringRulesFile))
	var file ringConfig
	if err := json.Unmarshal(raw, &file); err != nil || file.Version != ringVersion || file.Brightness != 60 {
		t.Fatalf("rewritten rules: %s %v", raw, err)
	}
	cfg, saved, err := control.load()
	if err != nil || !saved {
		t.Fatalf("load: %v %v", saved, err)
	}
	think, follow := cfg.Scenes["llm_thinking"], cfg.Scenes["llm_followup"]
	if think.Owner != "mine" || think.Shape != "comet" || !think.Rotate.On || think.Rotate.PeriodMS != 1500 || think.Level != 80 || think.Colors[0].Color != "#FF8800" {
		t.Fatalf("spin: %+v", think)
	}
	if follow.Shape != "full" || !follow.Breathe.On || follow.Breathe.PeriodMS != 2500 || follow.Colors[0].Color != "#3366FF" {
		t.Fatalf("breathe: %+v", follow)
	}
	if cfg.Scenes["idle"].Owner != "alice" || cfg.Scenes["alice_active"].Owner != "off" || cfg.Scenes["llm_speaking"].Shape != "alice" {
		t.Fatalf("owners: %+v", cfg.Scenes)
	}
	if event := cfg.Events["llm_error"]; !event.On || event.Effect != "flash" || event.Color != "#FF0000" {
		t.Fatalf("flash: %+v", event)
	}
	if event := cfg.Events["tool_call"]; event.On || event.Color != "#00FF00" {
		t.Fatalf("a flash that was off stays off and keeps its colour: %+v", event)
	}
	if persona := cfg.Personas["ask_llm"]; len(persona.Colors) != 1 || persona.Colors[0].Color != "#3366FF" {
		t.Fatalf("persona: %+v", persona)
	}
}

func TestRingControlSavesRulesAndRefusesPreviewWithoutPainter(t *testing.T) {
	control := &ringControl{dir: t.TempDir()}
	state, err := control.state()
	if err != nil || state["saved"] != false {
		t.Fatalf("fresh state: %v %v", state, err)
	}
	if _, err := control.save(ringConfig{Enabled: true, Brightness: 70, Personas: map[string]ringPersona{"ask_llm": {Colors: []ringStop{{Color: "#3366FF"}}}}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(control.dir, ringRulesFile))
	if err != nil {
		t.Fatal(err)
	}
	var file ringConfig
	if err := json.Unmarshal(raw, &file); err != nil || file.Version != ringVersion || file.Brightness != 70 ||
		file.Personas["ask_llm"].Colors[0].Color != "#3366FF" || file.Scenes["llm_speaking"].Shape != "alice" {
		t.Fatalf("saved rules: %s %v", raw, err)
	}
	if err := control.preview(ringPreview{Scene: &ringScene{Owner: "alice"}}); err == nil || !strings.Contains(err.Error(), "left to Alice") {
		t.Fatalf("preview of Alice's scene: %v", err)
	}
	if err := control.preview(ringPreview{}); err == nil {
		t.Fatal("an empty preview was accepted")
	}
	if err := control.preview(ringPreview{Scene: &ringScene{Owner: "mine", Shape: "full"}}); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("preview without led-painter: %v", err)
	}
	if _, err := control.setRunning(false); err != nil {
		t.Fatal(err)
	}
	if state, _ := control.state(); state["painter"].(map[string]any)["stopped"] != true {
		t.Fatalf("stop switch not reported: %v", state["painter"])
	}
	if _, err := control.setRunning(true); err != nil || control.exists(ringStopFile) {
		t.Fatalf("stop switch not removed: %v", err)
	}
}
