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
		if p == nil || p.quiet.shape != shAlice || p.quiet.stops[0].rgb != [3]float64{11, 218, 81} || p.quiet.animated() {
			t.Fatalf("%s: default look is not the malachite recolour: %+v", scene, p)
		}
	}
	if cfg.eventFX(evLLMError) != nil {
		t.Fatal("no event effects by default")
	}
}

func TestConfigRulesAndPersonas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "led.json")
	raw := `{"version":2,"enabled":true,"brightness":50,"offset":6,"scenes":{
"idle":{"owner":"mine","colors":[{"at":0,"color":"#102030"}],"shape":"full","level":40,"breathe":{"on":true,"period_ms":2000,"depth":50}},
"llm_thinking":{"owner":"mine","colors":[{"at":0.5,"color":"#FF8800"},{"at":0,"color":"#FF0000"}],"shape":"comet","count":2,"size":25,"rotate":{"on":true,"period_ms":1200,"dir":-1}}},
"events":{"llm_error":{"on":true,"effect":"ripple","color":"#FF0000"},"whisper":{"on":false,"effect":"flash","color":"#FFFFFF"}},
"personas":{"ask_llm":{"colors":[{"at":0,"color":"#0000FF"}]}}}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	idle := cfg.plan(scIdle, "")
	if idle == nil || !idle.idle || idle.quiet == nil || idle.alice != nil || idle.quiet.level != 0.2 || idle.quiet.breathe != 2*time.Second {
		t.Fatalf("idle plan: %+v", idle)
	}
	think := cfg.plan(scThinking, "other").quiet
	if think.shape != shComet || think.count != 2 || think.size != 0.25 || think.dir != -1 || think.rotate != 1200*time.Millisecond ||
		think.stops[0].rgb != [3]float64{255, 0, 0} || think.offset != 6 {
		t.Fatalf("thinking look: %+v", think)
	}
	if p := cfg.plan(scThinking, "ask_llm"); p.quiet.shape != shComet || len(p.quiet.stops) != 1 || p.quiet.stops[0].rgb != [3]float64{0, 0, 255} {
		t.Fatalf("persona colours not applied: %+v", p.quiet)
	}
	if p := cfg.plan(scSpeaking, "other"); p == nil || p.quiet.shape != shAlice {
		t.Fatalf("scene missing from the file must keep its default: %+v", p)
	}
	if f := cfg.eventFX(evLLMError); f == nil || f.kind != fxRipple || f.level != 0.5 {
		t.Fatalf("event effect: %+v", f)
	}
	if cfg.eventFX(evWhisper) != nil {
		t.Fatal("an event that is switched off must not flash")
	}
	cfg.Enabled = false
	if cfg.plan(scThinking, "") != nil || cfg.eventFX(evLLMError) != nil {
		t.Fatal("disabled rules must leave the ring to Alice")
	}
}

func TestOldRulesFileIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "led.json")
	if err := os.WriteFile(path, []byte(`{"enabled":true,"scenes":{"idle":{"effect":"breathe","color":"#FF0000"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err == nil {
		t.Fatal("a version 1 file must be reported")
	}
	if cfg.plan(scIdle, "") != nil || cfg.plan(scThinking, "") == nil {
		t.Fatal("with a refused file the defaults stay in force")
	}
}

func mine(edit func(*sceneCfg)) sceneCfg {
	s := sceneCfg{Owner: ownMine, Colors: []stopCfg{{Color: "#FF0000"}}, Shape: shFull, Level: 100}
	if edit != nil {
		edit(&s)
	}
	return s
}

func TestLooksRender(t *testing.T) {
	cfg := defaultConfig()
	src, dst := make([]byte, 72), make([]byte, 72)

	src[0] = 128 // Alice lights the first segment at half brightness
	cfg.sceneLook(mine(func(s *sceneCfg) { s.Shape, s.Colors = shAlice, []stopCfg{{Color: "#0AC850"}} }), nil).render(src, dst, 0, 1)
	if dst[1] != 100 || dst[4] != 0 {
		t.Fatalf("alice shape: %v", dst[:6])
	}

	cfg.sceneLook(mine(func(s *sceneCfg) { s.Level = 50 }), nil).render(src, dst, 0, 0.5)
	if dst[0] != 64 || dst[69] != 64 {
		t.Fatalf("full ring: %v", dst[:3])
	}

	// Градиент красный → синий по кругу: напротив красного — синий, между ними — смесь.
	two := mine(func(s *sceneCfg) { s.Colors = []stopCfg{{0, "#FF0000"}, {0.5, "#0000FF"}} })
	cfg.sceneLook(two, nil).render(src, dst, 0, 1)
	if dst[0] != 255 || dst[2] != 0 || dst[12*3] != 0 || dst[12*3+2] != 255 || dst[6*3] != 128 || dst[18*3+2] != 128 {
		t.Fatalf("ring gradient: %v %v %v %v", dst[:3], dst[18:21], dst[36:39], dst[54:57])
	}
	// Вращение сдвигает градиент: через полпериода красный и синий меняются местами.
	two.Rotate.On, two.Rotate.PeriodMS = true, 2000
	cfg.sceneLook(two, nil).render(src, dst, time.Second, 1)
	if dst[0] != 0 || dst[2] != 255 || dst[12*3] != 255 {
		t.Fatalf("rotated gradient: %v %v", dst[:3], dst[36:39])
	}
	// Во времени: всё кольцо одного цвета, цвет идёт по градиенту.
	two.Rotate.On, two.Spread, two.CycleMS = false, "time", 4000
	cfg.sceneLook(two, nil).render(src, dst, 2*time.Second, 1)
	if dst[2] != 255 || dst[23*3+2] != 255 || dst[0] != 0 {
		t.Fatalf("time gradient: %v", dst[:3])
	}

	// Один огонёк с хвостом в четверть кольца: голова в полную силу, хвост позади и гаснет.
	comet := mine(func(s *sceneCfg) { s.Shape, s.Size = shComet, 25 })
	cfg.sceneLook(comet, nil).render(src, dst, 0, 1)
	if dst[0] != 255 || dst[23*3] == 0 || dst[23*3] >= dst[0] || dst[1*3] != 0 || dst[12*3] != 0 {
		t.Fatalf("comet: head %d tail %d ahead %d far %d", dst[0], dst[23*3], dst[3], dst[36])
	}
	// Против часовой хвост с другой стороны.
	comet.Rotate.Dir = -1
	cfg.sceneLook(comet, nil).render(src, dst, 0, 1)
	if dst[1*3] == 0 || dst[23*3] != 0 {
		t.Fatalf("counter-clockwise comet: %d %d", dst[3], dst[23*3])
	}

	// Две дуги по четверти кольца: горят вокруг 0 и 12, между ними темно.
	arcs := mine(func(s *sceneCfg) { s.Shape, s.Count, s.Size = shArc, 2, 25 })
	cfg.sceneLook(arcs, nil).render(src, dst, 0, 1)
	lit := 0
	for i := 0; i < 24; i++ {
		if dst[i*3] > 0 {
			lit++
		}
	}
	if dst[0] != 255 || dst[12*3] != 255 || dst[6*3] != 0 || dst[18*3] != 0 || lit < 12 || lit > 16 {
		t.Fatalf("arcs: lit %d, %d %d %d", lit, dst[0], dst[18], dst[36])
	}

	// Дыхание: в начале периода темнее всего, в середине — в полную силу.
	breath := mine(func(s *sceneCfg) { s.Breathe.On, s.Breathe.PeriodMS, s.Breathe.Depth = true, 2000, 100 })
	lk := cfg.sceneLook(breath, nil)
	lk.render(src, dst, 0, 1)
	low := dst[0]
	lk.render(src, dst, time.Second, 1)
	if low != 0 || dst[0] != 255 || !lk.animated() {
		t.Fatalf("breathe: %d → %d", low, dst[0])
	}

	// Подгонка: «верх» сдвинут на 6 сегментов, сегменты идут в обратную сторону.
	cfg.Offset, cfg.Mirror = 6, true
	cfg.sceneLook(comet, nil).render(src, dst, 0, 1)
	if dst[6*3] != 255 || dst[5*3] == 0 || dst[7*3] != 0 {
		t.Fatalf("wiring: %d %d %d", dst[15], dst[18], dst[21])
	}
	cfg.Offset, cfg.Mirror = 0, false

	cfg.sceneLook(sceneCfg{Owner: ownOff}, nil).render(src, dst, 0, 1)
	if !allZero(dst) {
		t.Fatal("off must be dark")
	}
	if cfg.sceneLook(sceneCfg{Owner: ownAlice}, nil) != nil {
		t.Fatal("Alice's scenes have no look")
	}

	// Гамма делает тёмные цвета темнее, чистые каналы не трогает.
	cfg.Gamma = true
	cfg.sceneLook(mine(func(s *sceneCfg) { s.Colors = []stopCfg{{Color: "#FF8000"}} }), nil).render(src, dst, 0, 1)
	if dst[0] != 255 || dst[1] >= 100 || dst[1] == 0 {
		t.Fatalf("gamma: %v", dst[:3])
	}
}

func TestEventEffectsOverlay(t *testing.T) {
	cfg := defaultConfig()
	base := make([]byte, 72)
	for i := range base {
		base[i] = 40
	}
	frame := func(e eventCfg, at time.Duration) []byte {
		dst := append([]byte(nil), base...)
		cfg.makeFX(e).apply(dst, at, 1)
		return dst
	}
	red := eventCfg{On: true, Effect: fxFlash, Color: "#FF0000"}
	if f := frame(red, 50*time.Millisecond); f[0] != 255 || f[1] != 0 || f[70] != 0 {
		t.Fatalf("flash on: %v", f[:3])
	}
	if f := frame(red, 200*time.Millisecond); f[0] != 40 || f[1] != 40 {
		t.Fatalf("between flashes the scene shows through: %v", f[:3])
	}
	red.Effect = fxSweep
	if f := frame(red, 375*time.Millisecond); f[12*3] != 255 || f[13*3] != 40 || f[11*3] <= 40 || f[0] != 40 {
		t.Fatalf("sweep at half way: %v %v %v", f[33:36], f[36:39], f[39:42])
	}
	red.Effect = fxRipple
	f := frame(red, 475*time.Millisecond)                                                  // фронт волны на полпути от верха к низу: сегменты 6 и 18
	if f[6*3] < 180 || f[18*3] != f[6*3] || f[6*3+1] > 20 || f[0] != 40 || f[12*3] != 40 { // волна гаснет по пути
		t.Fatalf("ripple: %v %v %v %v", f[:3], f[18:21], f[36:39], f[54:57])
	}
	if cfg.makeFX(eventCfg{Effect: "nope"}).kind != fxFlash || cfg.makeFX(red).total() != 1190*time.Millisecond {
		t.Fatal("effect kinds")
	}
}

func TestPreviewRequest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "led-preview.json")
	os.WriteFile(path, []byte(`{"scene":{"owner":"mine","shape":"full"},"seconds":99,"offset":3}`), 0o644)
	pv := takePreview(path)
	if pv == nil || pv.Scene == nil || pv.Seconds != 5 || pv.Offset != 3 {
		t.Fatalf("preview: %+v", pv)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the request file must be removed once read")
	}
	os.WriteFile(path, []byte(`{"stop":true}`), 0o644)
	if pv := takePreview(path); pv == nil || !pv.Stop {
		t.Fatalf("stop: %+v", pv)
	}
	os.WriteFile(path, []byte(`{"seconds":3}`), 0o644)
	if takePreview(path) != nil {
		t.Fatal("an empty request is ignored")
	}
}

func TestTrackerScreenClock(t *testing.T) {
	tr := &tracker{followWin: 1500 * time.Millisecond}
	now := time.Now()
	steps := []struct {
		line, scene string
		changed     bool
	}{
		{line("screen_live_state", `,"on":true,"why":"clock"`), scScreen, true},
		{line("screen_live_state", `,"on":true,"why":"clock"`), scScreen, false},
		{line("native_request_shape", `,"request":"aaaaaaaa11","event_type":"voice_input"`), scIdle, true},
		{line("screen_live_state", `,"on":false,"why":"dialog"`), scIdle, false},
		{line("native_route_decision", `,"request":"aaaaaaaa11","route":"llm","rule":"ask_llm","source":"rule"`), scThinking, true},
		{line("screen_live_state", `,"on":true,"why":"clock"`), scThinking, false},
		{line("native_playback_status", `,"request":"aaaaaaaa11","finished_reported":false`), scScreen, true},
		{line("quasar-bridge starting", `,"version":"dev"`), scIdle, true},
	}
	for i, step := range steps {
		u := tr.feed(step.line, now)
		if tr.scene() != step.scene || u.changed != step.changed {
			t.Fatalf("step %d: scene %s changed %v, want %s %v", i, tr.scene(), u.changed, step.scene, step.changed)
		}
	}
	cfg, err := loadConfig(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatal(err)
	}
	if p := cfg.plan(scScreen, ""); p == nil || !p.quiet.dark || !p.alice.dark {
		t.Fatalf("screen clock must darken the ring by default: %+v", p)
	}
	cfg.Scenes[scScreen] = sceneCfg{Owner: ownAlice}
	if cfg.plan(scScreen, "") != nil {
		t.Fatal("owner alice must leave the ring to the SDK")
	}
}
