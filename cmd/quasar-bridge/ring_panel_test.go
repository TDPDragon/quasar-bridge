package main

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRingRulesNormalize(t *testing.T) {
	cfg, err := ringConfig{Enabled: true, Scenes: map[string]ringScene{"llm_thinking": {Effect: "spin", Color: "#ff8800"}}, Flashes: map[string]ringFlash{"llm_error": {Effect: "flash", Color: "#FF0000"}}}.normalize()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Brightness != 100 || len(cfg.Scenes) != len(ringSceneNames) || len(cfg.Flashes) != len(ringEventNames) {
		t.Fatalf("defaults not filled: %+v", cfg)
	}
	if got := cfg.Scenes["llm_thinking"]; got.Level != 100 || got.SpeedMS != 3000 {
		t.Fatalf("spin defaults: %+v", got)
	}
	if got := cfg.Flashes["llm_error"]; got.Count != 2 || got.SpeedMS != 350 {
		t.Fatalf("flash defaults: %+v", got)
	}
	for name, bad := range map[string]ringConfig{
		"effect":     {Scenes: map[string]ringScene{"idle": {Effect: "disco"}}},
		"idle":       {Scenes: map[string]ringScene{"idle": {Effect: "recolor", Color: "#FFFFFF"}}},
		"colour":     {Scenes: map[string]ringScene{"llm_speaking": {Effect: "solid", Color: "red"}}},
		"scene":      {Scenes: map[string]ringScene{"party": {Effect: "off"}}},
		"brightness": {Brightness: 140},
		"persona":    {Personas: map[string]string{"ask_llm": "green"}},
	} {
		if _, err := bad.normalize(); err == nil {
			t.Errorf("%s: invalid rules were accepted", name)
		}
	}
}

func TestRingControlSavesRulesAndRefusesPreviewWithoutPainter(t *testing.T) {
	control := &ringControl{dir: t.TempDir()}
	state, err := control.state()
	if err != nil || state["saved"] != false {
		t.Fatalf("fresh state: %v %v", state, err)
	}
	if _, err := control.save(ringConfig{Enabled: true, Brightness: 70, Personas: map[string]string{"ask_llm": "#3366FF"}}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(control.dir, ringRulesFile))
	if err != nil {
		t.Fatal(err)
	}
	var file ringConfig
	if err := json.Unmarshal(raw, &file); err != nil || file.Brightness != 70 || file.Personas["ask_llm"] != "#3366FF" || file.Scenes["llm_speaking"].Effect != "recolor" {
		t.Fatalf("saved rules: %s %v", raw, err)
	}
	if err := control.preview(ringPreview{Scene: &ringScene{Effect: "solid", Color: "#FFFFFF"}}); err == nil || !strings.Contains(err.Error(), "not running") {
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
