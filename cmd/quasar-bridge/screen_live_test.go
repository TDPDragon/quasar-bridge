package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	endpoint "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/endpoint"
	clock "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/endpoint/capabilities/clock"
	dnd "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/endpoint/capabilities/do_not_disturb"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"quasarbridge/internal/wire"
)

type screenSink struct {
	mu     sync.Mutex
	frames [][]byte
}

func (s *screenSink) send(_ context.Context, _ websocket.MessageType, b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames = append(s.frames, b)
	return nil
}

func (s *screenSink) draws(t *testing.T) []map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, b := range s.frames {
		for _, d := range wire.Decode(b, wire.ServerToClient).Server.GetEvent().GetPush().GetDirectives() {
			if d.GetName() == "draw_led_screen" {
				out = append(out, d.GetPayload().AsMap())
			}
		}
	}
	return out
}

func screenLiveFixture(t *testing.T, source string) (*screenControl, *screenSink) {
	t.Helper()
	dir := t.TempDir()
	if err := writeBlankGIF(filepath.Join(dir, "fake.gif")); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nwhile [ $# -gt 0 ]; do [ \"$1\" = -out ] && cp " + filepath.Join(dir, "fake.gif") + " \"$2\"; shift; done\n"
	if err := os.WriteFile(filepath.Join(dir, screenBinaryFile), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := &screenControl{dir: dir, sdk: t.TempDir()}
	c.liveInit()
	cfg := screenDefaults()
	cfg.Source = source
	if err := c.write(screenRulesFile, cfg); err != nil {
		t.Fatal(err)
	}
	sink := &screenSink{}
	c.sw.links = []*screenLink{{ctx: context.Background(), down: sink.send}}
	return c, sink
}

func screenFirst(payload map[string]any) map[string]any {
	seq, _ := payload["animation_sequence"].([]any)
	if len(seq) == 0 {
		return nil
	}
	item, _ := seq[0].(map[string]any)
	return item
}

func TestScreenLiveMine(t *testing.T) {
	c, sink := screenLiveFixture(t, "mine")
	ctx := context.Background()
	now := time.Now().Add(time.Hour).Truncate(time.Minute).Add(20 * time.Second)
	if next := c.liveStep(ctx, now); !next.Equal(now.Truncate(time.Minute).Add(time.Minute)) {
		t.Fatalf("next = %v", next)
	}
	draws := sink.draws(t)
	if len(draws) != 1 || screenFirst(draws[0])["endless"] != true {
		t.Fatalf("draws = %v", draws)
	}
	link, _ := screenFirst(draws[0])["frontal_led_image"].(string)
	if !strings.HasPrefix(link, screenMediaBase+"/screen-gif/live-") {
		t.Fatalf("url = %q", link)
	}
	m := screenVersioned.FindStringSubmatch(filepath.Base(link))
	if m == nil {
		t.Fatalf("url not versioned: %q", link)
	}
	if _, err := os.Stat(filepath.Join(c.dir, screenGIFDir, m[1]+".gif")); err != nil {
		t.Fatal(err)
	}
	// Same minute, nothing changed: no new push.
	c.liveStep(ctx, now.Add(10*time.Second))
	if n := len(sink.draws(t)); n != 1 {
		t.Fatalf("repeat push in the same minute: %d", n)
	}
	// Alice talks: wait for her, then draw again.
	c.live.mu.Lock()
	c.live.dialogUntil = now.Add(30 * time.Second)
	c.live.mu.Unlock()
	if next := c.liveStep(ctx, now.Add(12*time.Second)); !next.Equal(now.Add(30 * time.Second)) {
		t.Fatalf("during dialog next = %v", next)
	}
	if n := len(sink.draws(t)); n != 1 {
		t.Fatalf("pushed during a dialog: %d", n)
	}
	c.liveStep(ctx, now.Add(31*time.Second))
	if n := len(sink.draws(t)); n != 2 {
		t.Fatalf("no push after the dialog: %d", n)
	}
	// Back to Yandex: one black frame without a loop.
	cfg := screenDefaults()
	if err := c.write(screenRulesFile, cfg); err != nil {
		t.Fatal(err)
	}
	c.liveStep(ctx, now.Add(40*time.Second))
	draws = sink.draws(t)
	if len(draws) != 3 || screenFirst(draws[2])["endless"] != nil || !strings.HasSuffix(screenFirst(draws[2])["frontal_led_image"].(string), "/blank.gif") {
		t.Fatalf("give back = %v", draws)
	}
	c.liveStep(ctx, now.Add(50*time.Second))
	if n := len(sink.draws(t)); n != 3 {
		t.Fatalf("blank repeated: %d", n)
	}
}

func TestScreenLiveYandexQuiet(t *testing.T) {
	c, sink := screenLiveFixture(t, "yandex")
	c.liveStep(context.Background(), time.Now())
	if n := len(sink.draws(t)); n != 0 {
		t.Fatalf("Yandex clock got %d pushes", n)
	}
}

func TestScreenLiveQuiet(t *testing.T) {
	c, sink := screenLiveFixture(t, "mine")
	ctx := context.Background()
	now := time.Now().Add(time.Hour).Truncate(time.Minute).Add(20 * time.Second)
	c.liveStep(ctx, now)
	if n := len(sink.draws(t)); n != 1 {
		t.Fatalf("clock not drawn: %d", n)
	}
	// «Алиса, выключи часы»: the speaker reports the clock hidden.
	off, err := anypb.New(&clock.TClockCapability{State: &clock.TClockCapability_TState{IsShown: false}})
	if err != nil {
		t.Fatal(err)
	}
	var q screenQuiet
	if !quietPart(off, nil, &q) {
		t.Fatal("clock capability not recognised")
	}
	c.observeQuiet(q, "update")
	c.liveStep(ctx, now.Add(5*time.Second))
	draws := sink.draws(t)
	if len(draws) != 2 || !strings.HasSuffix(screenFirst(draws[1])["frontal_led_image"].(string), "/blank.gif") {
		t.Fatalf("clock off did not blank the screen: %v", draws)
	}
	// «Не беспокоить» keeps it dark even after the clock is back on.
	raw, _ := proto.Marshal(&dnd.TDoNotDisturbCapability{State: &dnd.TDoNotDisturbCapability_TState{IsDoNotDisturbEnabled: true}})
	q = screenQuiet{}
	quietPart(nil, &endpoint.TAnyCapabilityHolder{CapabilityType: endpoint.TCapability_DoNotDisturbCapabilityType, RawCapability: raw}, &q)
	shown := true
	q.clockShown = &shown
	c.observeQuiet(q, "request")
	if got := c.quietReason(); got != "do_not_disturb" {
		t.Fatalf("quiet = %q", got)
	}
	c.liveStep(ctx, now.Add(10*time.Second))
	if n := len(sink.draws(t)); n != 2 {
		t.Fatalf("pushed during do not disturb: %d", n)
	}
	off2 := false
	c.observeQuiet(screenQuiet{dnd: &off2}, "update")
	c.liveStep(ctx, now.Add(15*time.Second))
	draws = sink.draws(t)
	if len(draws) != 3 || screenFirst(draws[2])["endless"] != true {
		t.Fatalf("clock not back after quiet: %v", draws)
	}
}

func TestScreenLiveClockFile(t *testing.T) {
	c, sink := screenLiveFixture(t, "mine")
	file := filepath.Join(t.TempDir(), "clock_display_state")
	was := screenClockStateFile
	screenClockStateFile = file
	t.Cleanup(func() { screenClockStateFile = was })
	write := func(s string) {
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	now := time.Now().Add(time.Hour).Truncate(time.Minute)
	write(`{"brightness":0.015,"clockEnabled":false,"isClockOn":false,"showClockDuringDnd":false}`)
	c.liveStep(ctx, now)
	if n := len(sink.draws(t)); n != 0 {
		t.Fatalf("clock drawn while switched off: %d", n)
	}
	write(`{"brightness":0.015,"clockEnabled":true,"isClockOn":true,"showClockDuringDnd":false}`)
	c.liveStep(ctx, now.Add(time.Second))
	if n := len(sink.draws(t)); n != 1 {
		t.Fatalf("clock not drawn after «включи часы»: %d", n)
	}
	// «Не беспокоить» hides the clock unless the app says to keep it.
	on := true
	c.observeQuiet(screenQuiet{dnd: &on}, "update")
	c.liveStep(ctx, now.Add(2*time.Second))
	if n := len(sink.draws(t)); n != 2 {
		t.Fatalf("no blank during do not disturb: %d", n)
	}
	write(`{"brightness":0.015,"clockEnabled":true,"isClockOn":true,"showClockDuringDnd":true}`)
	c.liveStep(ctx, now.Add(3*time.Second))
	draws := sink.draws(t)
	if len(draws) != 3 || screenFirst(draws[2])["endless"] != true {
		t.Fatalf("clock kept during do not disturb not drawn: %v", draws)
	}
}

func TestScreenLiveTwoNames(t *testing.T) {
	c, sink := screenLiveFixture(t, "mine")
	ctx := context.Background()
	now := time.Now().Add(time.Hour).Truncate(time.Minute)
	for i := range 5 {
		c.liveStep(ctx, now.Add(time.Duration(i)*time.Minute))
	}
	draws := sink.draws(t)
	urls := map[string]bool{}
	files := map[string]int{}
	for i, d := range draws {
		u := screenFirst(d)["frontal_led_image"].(string)
		// The SDK never fetches a URL again, so every push needs a URL of its own.
		if urls[u] {
			t.Fatalf("push %d reuses URL %s", i, u)
		}
		urls[u] = true
		m := screenVersioned.FindStringSubmatch(filepath.Base(u))
		if m == nil {
			t.Fatalf("push %d URL is not versioned: %s", i, u)
		}
		files[m[1]]++
	}
	if len(draws) != 5 || len(files) != 2 || files["live-0"] == 0 || files["live-1"] == 0 {
		t.Fatalf("files = %v", files)
	}
	left, _ := filepath.Glob(filepath.Join(c.dir, screenGIFDir, "*.gif"))
	if len(left) != 2 {
		t.Fatalf("files left: %v", left)
	}
}

// Bridge removes its own old pictures from the SDK cache, keeps the last two
// and never touches the pictures of Yandex or the fixed blank and dark ones.
func TestScreenSDKCachePrune(t *testing.T) {
	c, sink := screenLiveFixture(t, "mine")
	cache := filepath.Join(c.sdk, screenGIFCache, "3.367.25")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	prefix := strings.ReplaceAll(screenMediaBase+"/screen-gif/", "/", ",")
	for _, n := range []string{prefix + "live-0.gif", prefix + "live-1796937240400.gif", prefix + "blank.gif", prefix + "dark.gif",
		"https:,,static-alice.s3.yandex.net,led-production,player,pause.gif"} {
		if err := os.WriteFile(filepath.Join(cache, n), []byte("GIF89a"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	now := time.Now().Add(time.Hour).Truncate(time.Minute)
	for i := range 4 {
		c.liveStep(ctx, now.Add(time.Duration(i)*time.Minute))
		// The SDK stores what it fetched under the URL.
		draws := sink.draws(t)
		u := screenFirst(draws[len(draws)-1])["frontal_led_image"].(string)
		if err := os.WriteFile(filepath.Join(cache, strings.ReplaceAll(u, "/", ",")), []byte("GIF89a"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	left, _ := os.ReadDir(cache)
	var names []string
	for _, e := range left {
		names = append(names, e.Name())
	}
	draws := sink.draws(t)
	want := map[string]bool{prefix + "blank.gif": true, prefix + "dark.gif": true, "https:,,static-alice.s3.yandex.net,led-production,player,pause.gif": true}
	for _, d := range draws[len(draws)-2:] {
		want[strings.ReplaceAll(screenFirst(d)["frontal_led_image"].(string), "/", ",")] = true
	}
	if len(names) != len(want) {
		t.Fatalf("cache = %v", names)
	}
	for _, n := range names {
		if !want[n] {
			t.Fatalf("cache kept %s: %v", n, names)
		}
	}
}

func TestScreenGIFHandlerVersioned(t *testing.T) {
	c, _ := screenLiveFixture(t, "mine")
	if err := os.MkdirAll(c.path(screenGIFDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.path(screenGIFDir), "live-0.gif"), []byte("GIF89a-live0"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	c.gifHandler().ServeHTTP(rec, httptest.NewRequest("GET", "/screen-gif/live-0.v1796948160123.gif", nil))
	if rec.Code != 200 || rec.Body.String() != "GIF89a-live0" {
		t.Fatalf("versioned fetch = %d %q", rec.Code, rec.Body.String())
	}
}

func TestScreenScenarios(t *testing.T) {
	c, sink := screenLiveFixture(t, "mine")
	ctx := context.Background()
	now := time.Now().Add(time.Hour).Truncate(time.Minute).Add(10 * time.Second)
	last := func() string {
		draws := sink.draws(t)
		if len(draws) == 0 {
			return ""
		}
		first := screenFirst(draws[len(draws)-1])
		return filepath.Base(first["frontal_led_image"].(string)) + map[bool]string{true: " endless"}[first["endless"] == true]
	}
	c.liveStep(ctx, now)
	if got := last(); !strings.HasPrefix(got, "live-") {
		t.Fatalf("clock first: %q", got)
	}
	// Music starts: the screen goes back to Yandex for its waves.
	c.activityFromDirectives([]string{"tts_play_placeholder", "audio_play"}, 0, now)
	c.liveStep(ctx, now.Add(time.Second))
	if got := last(); got != "blank.gif" {
		t.Fatalf("music: %q", got)
	}
	n := len(sink.draws(t))
	c.liveStep(ctx, now.Add(2*time.Minute))
	if len(sink.draws(t)) != n {
		t.Fatal("pushed again while music plays")
	}
	// A timer with "off": dark, then the clock is back once music and timer are over.
	cfg := screenDefaults()
	cfg.Source = "mine"
	cfg.Scenarios = map[string]string{"timer": "off"}
	if err := c.write(screenRulesFile, cfg); err != nil {
		t.Fatal(err)
	}
	at := now.Add(3 * time.Minute)
	c.activityFromDirectives([]string{"timer_set_directive"}, 10, at)
	if next := c.liveStep(ctx, at); !next.Equal(at.Add(10*time.Second + screenTimerTail)) {
		t.Fatalf("timer wake = %v", next.Sub(at))
	}
	if got := last(); got != "dark.gif endless" {
		t.Fatalf("timer off: %q", got)
	}
	c.activityFromDirectives([]string{"player_pause"}, 0, at)
	c.liveStep(ctx, at.Add(2*time.Minute))
	if got := last(); !strings.HasPrefix(got, "live-") || !strings.HasSuffix(got, " endless") {
		t.Fatalf("clock not back: %q", got)
	}
	if _, err := (screenConfig{Scenarios: map[string]string{"music": "disco"}}).normalize(); err == nil {
		t.Fatal("bad scenario mode accepted")
	}
}

func TestScreenSDKLog(t *testing.T) {
	if _, s, ok := parseSDKScreenLine("I/quark-native( 5248): [5248:5590] [2026-12-11 01:23:16.651] [yandexstation_2] [info] [device_state_handler.cpp:901] Playing (ring - screen): 1 - 32"); !ok || s != 32 {
		t.Fatalf("parse = %d %v", s, ok)
	}
	if _, _, ok := parseSDKScreenLine("continue playing when otherwise idle/music/timer animation should be used"); ok {
		t.Fatal("parsed a line without states")
	}
	old, quick := screenSDKIdleSettle, screenSDKIdleQuick
	screenSDKIdleSettle, screenSDKIdleQuick = 20*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { screenSDKIdleSettle, screenSDKIdleQuick = old, quick })
	c, _ := screenLiveFixture(t, "mine")
	now := time.Now()
	c.live.dialogUntil = now.Add(15 * time.Second)
	// Music from the app: the waves are seen in the log.
	c.observeSDK(sdkScreenMusic, now)
	if !c.live.activity.music {
		t.Fatal("music not seen")
	}
	// Idle only for a moment between turns of a dialog: nothing changes.
	c.observeSDK(sdkScreenIdle, now)
	c.observeSDK(6, now.Add(5*time.Millisecond))
	time.Sleep(60 * time.Millisecond)
	c.live.mu.Lock()
	music, until := c.live.activity.music, c.live.dialogUntil
	c.live.mu.Unlock()
	if !music || until.IsZero() {
		t.Fatal("a short idle ended the dialog")
	}
	// Idle for good: no music, Alice is done, the clock may come back now.
	c.setActivity(func(a *screenActivity) { a.timerUntil = now.Add(time.Minute + screenTimerTail) }, "test")
	at := now.Add(time.Second)
	c.observeSDK(sdkScreenIdle, at)
	time.Sleep(60 * time.Millisecond)
	c.live.mu.Lock()
	a, until := c.live.activity, c.live.dialogUntil
	c.live.mu.Unlock()
	if a.music || !until.IsZero() {
		t.Fatalf("idle: music=%v dialog=%v", a.music, until)
	}
	if a.timerUntil.IsZero() {
		t.Fatal("a timer still counting was dropped")
	}
}

func TestScreenDNDSchedule(t *testing.T) {
	file := filepath.Join(t.TempDir(), "user_config.dat")
	write := func(mode string) {
		raw := append([]byte("\n\xa5\xd1\x05\n\x010\x12"), []byte(`{"adbd":{},"device_config":{"dndMode":`+mode+`,"other":{"x":1}}}`)...)
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	msk := time.FixedZone("MSK", 3*3600)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 11, h, m, 0, 0, msk).UTC() }
	write(`{"enabled":true,"ends":"08:00:00+0300","features":{"allowIncomingCalls":true},"platformSettings":{"showClock":false},"starts":"02:00:00+0300"}`)
	for _, c := range []struct {
		h, m int
		on   bool
	}{{1, 59, false}, {2, 0, true}, {2, 34, true}, {7, 59, true}, {8, 0, false}, {14, 0, false}} {
		on, clock := readScreenDND(file, at(c.h, c.m))
		if on == nil || *on != c.on || clock == nil || *clock {
			t.Fatalf("%02d:%02d: on=%v clock=%v", c.h, c.m, on, clock)
		}
	}
	write(`{"enabled":true,"ends":"07:00:00+0300","platformSettings":{"showClock":true},"starts":"23:00:00+0300"}`)
	if on, _ := readScreenDND(file, at(23, 30)); on == nil || !*on {
		t.Fatal("over midnight, before 0:00")
	}
	if on, _ := readScreenDND(file, at(6, 0)); on == nil || !*on {
		t.Fatal("over midnight, after 0:00")
	}
	write(`{"enabled":false,"ends":"08:00:00+0300","starts":"02:00:00+0300"}`)
	if on, _ := readScreenDND(file, at(3, 0)); on == nil || *on {
		t.Fatal("switched off schedule counted")
	}
	// The schedule wins over the speaker's late report.
	off, yes := false, true
	if (screenQuiet{dnd: &off, dndFile: &yes}).reason() != "do_not_disturb" {
		t.Fatal("schedule ignored")
	}
	if (screenQuiet{dnd: &yes, dndFile: &off}).reason() != "" {
		t.Fatal("late report won over the schedule")
	}
}
