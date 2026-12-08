package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func line(msg, rest string) string {
	return `{"time":"2026-12-09T10:00:00Z","level":"INFO","msg":"` + msg + `"` + rest + "}\n"
}

func TestTrackerFollowsLocalModelTurn(t *testing.T) {
	tr := &tracker{followWin: 1500 * time.Millisecond}
	now := time.Now()
	steps := []struct{ line, scene, event string }{
		{line("native_request_shape", `,"request":"aaaaaaaa11","event_type":"voice_input"`), scIdle, ""},
		{line("native_route_decision", `,"request":"aaaaaaaa11","route":"llm","rule":"ask_llm","source":"rule"`), scThinking, ""},
		{line("assistant_tool", `,"tool":"current_time","phase":"context"`), scThinking, ""},
		{line("assistant_tool", `,"tool":"web_search","phase":"model"`), scThinking, evToolCall},
		{line("native_route", `,"request":"aaaaaaaa11","route":"llm"`), scSpeaking, ""},
		{line("native_playback_status", `,"request":"aaaaaaaa11","finished_reported":true`), scIdle, ""},
		{line("native_request_shape", `,"request":"bbbbbbbb22","event_type":"voice_input"`), scFollow, ""},
		{line("native_route_decision", `,"request":"bbbbbbbb22","route":"yandex","rule":"speaker_playback","source":"rule"`), scIdle, ""},
		{line("native_llm_failed", `,"request":"bbbbbbbb22","error":"timeout"`), scIdle, evLLMError},
		{line("quasar-bridge starting", `,"version":"dev"`), scIdle, evBridgeStart},
	}
	for i, step := range steps {
		u := tr.feed(step.line, now)
		if tr.scene() != step.scene || u.event != step.event {
			t.Fatalf("step %d: scene %s event %q, want %s %q", i, tr.scene(), u.event, step.scene, step.event)
		}
	}
	if tr.rule != "" {
		t.Fatalf("rule %q survived a Yandex turn", tr.rule)
	}
}

func TestConfigDefaultsMatchV4(t *testing.T) {
	cfg, err := loadConfig(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.plan(scIdle, "") != nil {
		t.Fatal("idle must stay with Alice by default")
	}
	for _, scene := range []string{scThinking, scSpeaking, scFollow} {
		p := cfg.plan(scene, "")
		if p == nil || p.quiet.effect != fxRecolor || p.quiet.g != 218 {
			t.Fatalf("%s: default look is not the malachite recolour: %+v", scene, p)
		}
	}
	if cfg.flashLook(evLLMError) != nil {
		t.Fatal("no flashes by default")
	}
}

func TestConfigRulesAndPersonas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "led.json")
	raw := `{"enabled":true,"brightness":50,"scenes":{"idle":{"effect":"breathe","color":"#102030","level":40,"speed_ms":2000},"llm_thinking":{"effect":"spin","color":"#FF8800"}},
"flashes":{"llm_error":{"effect":"flash","color":"#FF0000","count":3,"speed_ms":300}},"personas":{"ask_llm":"#0000FF"}}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	idle := cfg.plan(scIdle, "")
	if idle == nil || !idle.idle || idle.quiet == nil || idle.alice != nil || idle.quiet.level != 0.2 {
		t.Fatalf("idle plan: %+v", idle)
	}
	if p := cfg.plan(scThinking, "ask_llm"); p == nil || p.quiet.effect != fxSpin || p.quiet.b != 255 || p.quiet.r != 0 {
		t.Fatalf("persona colour not applied: %+v", p)
	}
	if p := cfg.plan(scSpeaking, "other"); p == nil || p.quiet.effect != fxRecolor {
		t.Fatalf("scene missing from the file must keep its default: %+v", p)
	}
	if f := cfg.flashLook(evLLMError); f == nil || f.count != 3 || f.total() != 900*time.Millisecond {
		t.Fatalf("flash: %+v", f)
	}
	cfg.Enabled = false
	if cfg.plan(scThinking, "") != nil || cfg.flashLook(evLLMError) != nil {
		t.Fatal("disabled rules must leave the ring to Alice")
	}
}

func TestLooksRender(t *testing.T) {
	src, dst := make([]byte, 72), make([]byte, 72)
	src[0] = 128 // Alice lights the first segment at half brightness
	(&look{effect: fxRecolor, r: 10, g: 200, b: 80, level: 1, period: time.Second}).render(src, dst, 0, 1)
	if dst[1] != 100 || dst[4] != 0 {
		t.Fatalf("recolour: %v", dst[:6])
	}
	(&look{effect: fxSolid, r: 255, g: 0, b: 0, level: 0.5, period: time.Second}).render(src, dst, 0, 0.5)
	if dst[0] != 64 || dst[69] != 64 {
		t.Fatalf("solid: %v", dst[:3])
	}
	(&look{effect: fxOff, level: 1, period: time.Second}).render(src, dst, 0, 1)
	if !allZero(dst) {
		t.Fatal("off must be dark")
	}
}
