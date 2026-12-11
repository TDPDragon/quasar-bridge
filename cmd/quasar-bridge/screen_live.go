package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"quasarbridge/internal/wire"
)

// «Мои часы» on the speaker. Writing to the LED screen next to the SDK always
// flickers, so Bridge lets the SDK draw: screen-painter renders a GIF of the
// screen up to the next whole minute, Bridge serves it on the loopback media
// port and pushes a draw_led_screen directive with the endless flag. A new GIF
// goes out every minute, after every dialog with Alice (a new request
// interrupts the animation) and after the speaker reconnects.

const (
	screenGIFDir       = "screen-gifs"
	screenLiveRules    = "screen-live-rules.json"
	screenLiveTail     = 5 * time.Second        // each GIF runs this far past the minute
	screenLiveLead     = 400 * time.Millisecond // render, push and download time
	screenDialogQuiet  = 8 * time.Second        // after the last frame from the cloud in a dialog
	screenDialogLonger = 15 * time.Second       // when the cloud drew its own picture
	screenRenderLimit  = 8 * time.Second
)

var screenMediaBase = "http://127.0.0.1:8444"

type screenLive struct {
	mu           sync.Mutex
	wake         chan struct{}
	shown        bool // an endless picture of ours should be on the screen
	pushedAt     time.Time
	file         string
	errText      string
	previewUntil time.Time
	dialogUntil  time.Time // Alice is busy with the screen until then
	cloudDrew    bool
	onScreen     bool // what led-painter was last told
	quiet        screenQuiet
	slot         map[string]int // last slot used per picture kind
	stamp        int64          // version of the last picture URL
	urls         []string       // the last picture URLs, kept in the SDK cache
	activity     screenActivity
	dark         bool      // our endless black picture is on the screen
	sdk          screenSDK // what the SDK last said it plays on the screen
}

// setOnScreen tells led-painter (through bridge.log) whether our endless
// picture is on the screen. While it plays the SDK keeps the ring in its
// "speaking" animation, so the ring tab has a scene for it.
func (c *screenControl) setOnScreen(on bool, why string) {
	c.live.mu.Lock()
	changed := c.live.onScreen != on
	c.live.onScreen = on
	c.live.mu.Unlock()
	if changed {
		slog.Info("screen_live_state", "on", on, "why", why)
	}
}

func (c *screenControl) liveInit() {
	c.live.wake = make(chan struct{}, 1)
}

// kick asks the live loop to look at the screen again now.
func (c *screenControl) kick() {
	if c == nil || c.live.wake == nil {
		return
	}
	select {
	case c.live.wake <- struct{}{}:
	default:
	}
}

func (c *screenControl) liveLoop(ctx context.Context) {
	if c == nil {
		return
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.live.wake:
		case <-timer.C:
		}
		next := c.liveStep(ctx, time.Now())
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(time.Until(next))
	}
}

func screenNextMinute(now time.Time) time.Time {
	return now.Truncate(time.Minute).Add(time.Minute)
}

// liveStep brings the screen in line with screen.json and says when to look again.
func (c *screenControl) liveStep(ctx context.Context, now time.Time) time.Time {
	cfg, _, err := c.load()
	quiet := c.quietReason()
	mine := err == nil && cfg.Source == "mine" && quiet == ""
	scene, mode, sceneUntil := "", "", time.Time{}
	if mine {
		scene, mode, sceneUntil = c.activeScene(cfg, now)
	}
	// Look again when a timer scenario ends, or in a minute at the latest.
	later := func(t time.Time) time.Time {
		if !sceneUntil.IsZero() && sceneUntil.Before(t) {
			return sceneUntil
		}
		return t
	}
	c.live.mu.Lock()
	shown, previewUntil, dialogUntil := c.live.shown, c.live.previewUntil, c.live.dialogUntil
	c.live.mu.Unlock()
	if now.Before(previewUntil) {
		return previewUntil
	}
	if !mine || mode == screenModeYandex {
		if shown {
			if err := c.pushBlank(); err != nil && !errors.Is(err, errScreenOffline) {
				c.liveError(err)
				return now.Add(15 * time.Second)
			}
			c.live.mu.Lock()
			c.live.shown, c.live.file, c.live.dark = false, "", false
			c.live.mu.Unlock()
		}
		c.setOnScreen(false, cmp.Or(quiet, scene, "yandex"))
		return later(now.Add(time.Minute))
	}
	if now.Before(dialogUntil) {
		return dialogUntil
	}
	if c.liveLink() == nil {
		return now.Add(15 * time.Second)
	}
	if mode == screenModeOff {
		c.live.mu.Lock()
		dark := c.live.dark
		c.live.mu.Unlock()
		if !dark {
			if err := c.pushDark(); err != nil {
				c.liveError(err)
				return now.Add(15 * time.Second)
			}
			c.live.mu.Lock()
			c.live.shown, c.live.dark, c.live.pushedAt, c.live.file = true, true, time.Time{}, ""
			c.live.mu.Unlock()
		}
		c.setOnScreen(true, scene+"_off")
		return later(now.Add(time.Minute))
	}
	// A GIF pushed this minute is still good unless something changed.
	c.live.mu.Lock()
	fresh := c.live.shown && !c.live.dark && c.live.pushedAt.Truncate(time.Minute).Equal(now.Truncate(time.Minute)) && !c.live.pushedAt.Before(dialogUntil) && !c.live.pushedAt.Before(previewUntil)
	c.live.mu.Unlock()
	next := screenNextMinute(now)
	if fresh && !c.liveDirty(now) {
		return next
	}
	at := now.Add(screenLiveLead)
	file, err := c.renderGIF(ctx, c.path(screenRulesFile), at, next.Add(screenLiveTail), "live")
	if err == nil {
		err = c.sendFresh(file, true)
	}
	if err != nil {
		c.liveError(err)
		return now.Add(15 * time.Second)
	}
	c.live.mu.Lock()
	c.live.shown, c.live.pushedAt, c.live.file, c.live.errText, c.live.dark = true, now, file, "", false
	c.live.mu.Unlock()
	c.setOnScreen(true, "clock")
	c.pruneGIFs(file)
	return next
}

// liveDirty is set by a save: the rules changed after the last push.
func (c *screenControl) liveDirty(now time.Time) bool {
	info, err := os.Stat(c.path(screenRulesFile))
	if err != nil {
		return false
	}
	c.live.mu.Lock()
	defer c.live.mu.Unlock()
	return info.ModTime().After(c.live.pushedAt)
}

func (c *screenControl) liveError(err error) {
	c.live.mu.Lock()
	changed := c.live.errText != err.Error()
	c.live.errText = err.Error()
	c.live.mu.Unlock()
	if changed {
		slog.Warn("screen_live_failed", "error", err.Error())
	}
}

func (c *screenControl) gifURL(file string) string {
	return screenMediaBase + "/screen-gif/" + filepath.Base(file)
}

// The SDK keeps every picture in gif_cache under its URL and never fetches
// a URL it has seen again, even when the cached file is gone ("Can't parse gif
// animation"). So every rendered picture goes out under a URL of its own,
// live-0.v<stamp>.gif, served from the file live-0.gif, and Bridge removes its
// older pictures from gif_cache itself: the SDK never cleans it.
var screenVersioned = regexp.MustCompile(`^(.+)\.v[0-9]+\.gif$`)

const screenCacheKeep = 2 // the picture playing and the one before it

// sendFresh pushes a rendered picture under a new URL and prunes the cache.
func (c *screenControl) sendFresh(file string, endless bool) error {
	c.live.mu.Lock()
	stamp := time.Now().UnixMilli()
	if stamp <= c.live.stamp {
		stamp = c.live.stamp + 1
	}
	c.live.stamp = stamp
	c.live.mu.Unlock()
	url := fmt.Sprintf("%s/screen-gif/%s.v%d.gif", screenMediaBase, strings.TrimSuffix(filepath.Base(file), ".gif"), stamp)
	if err := c.sendDraw(screenDrawRequest{URLs: []string{url}, Endless: endless}); err != nil {
		return err
	}
	c.live.mu.Lock()
	c.live.urls = append(c.live.urls, url)
	if len(c.live.urls) > screenCacheKeep {
		c.live.urls = c.live.urls[len(c.live.urls)-screenCacheKeep:]
	}
	keep := append([]string(nil), c.live.urls...)
	c.live.mu.Unlock()
	c.pruneSDKCache(keep)
	return nil
}

// pruneSDKCache removes Bridge's own pictures from the SDK gif_cache, except
// the fixed blank.gif and dark.gif and the URLs in keep. Pictures of Yandex
// are never touched.
func (c *screenControl) pruneSDKCache(keep []string) {
	prefix := strings.ReplaceAll(screenMediaBase+"/screen-gif/", "/", ",")
	kept := map[string]bool{}
	for _, u := range keep {
		kept[strings.ReplaceAll(u, "/", ",")] = true
	}
	files, _ := filepath.Glob(filepath.Join(c.sdk, screenGIFCache, "*", prefix+"*"))
	removed := 0
	for _, f := range files {
		name := filepath.Base(f)
		switch strings.TrimPrefix(name, prefix) {
		case "blank.gif", "dark.gif":
			continue
		}
		if kept[name] {
			continue
		}
		if os.Remove(f) == nil {
			removed++
		}
	}
	if removed > 0 {
		slog.Debug("screen_cache_pruned", "removed", removed)
	}
}

// renderGIF asks screen-painter for a GIF of the rules between at and until.
func (c *screenControl) renderGIF(ctx context.Context, rules string, at, until time.Time, prefix string) (string, error) {
	if !c.exists(screenBinaryFile) {
		return "", errors.New("screen-painter is not installed")
	}
	dir := c.path(screenGIFDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	// The SDK caches every picture under its URL and never cleans the cache,
	// but fetches the URL again on every draw. So each kind of picture takes
	// turns between two fixed names: the cache keeps two files, not one per minute.
	c.live.mu.Lock()
	if c.live.slot == nil {
		c.live.slot = map[string]int{}
	}
	slot := 1 - c.live.slot[prefix]
	c.live.slot[prefix] = slot
	c.live.mu.Unlock()
	file := filepath.Join(dir, fmt.Sprintf("%s-%d.gif", prefix, slot))
	tmp := file + ".tmp"
	ctx, cancel := context.WithTimeout(ctx, screenRenderLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.path(screenBinaryFile), "-render-gif", "-rules", rules,
		"-at", at.Format(time.RFC3339Nano), "-until", until.Format(time.RFC3339Nano), "-out", tmp)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		_ = os.Remove(tmp)
		return "", fmt.Errorf("screen render failed: %v %s", err, strings.TrimSpace(stderr.String()))
	}
	if err := os.Rename(tmp, file); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return file, nil
}

// pruneGIFs removes pictures named the old way, one name per minute.
func (c *screenControl) pruneGIFs(keep string) {
	files, _ := filepath.Glob(filepath.Join(c.path(screenGIFDir), "*-*.gif"))
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".gif")
		if i := strings.LastIndexByte(name, '-'); f != keep && i >= 0 && len(name)-i > 2 {
			_ = os.Remove(f)
		}
	}
}

// pushBlank shows one black frame without a loop: when it ends the SDK goes
// back to its own screen.
func (c *screenControl) pushBlank() error {
	file := filepath.Join(c.path(screenGIFDir), "blank.gif")
	if !c.exists(filepath.Join(screenGIFDir, "blank.gif")) {
		if err := os.MkdirAll(c.path(screenGIFDir), 0o755); err != nil {
			return err
		}
		if err := writeBlankGIF(file); err != nil {
			return err
		}
	}
	return c.sendDraw(screenDrawRequest{URLs: []string{c.gifURL(file)}})
}

// pushDark keeps the screen black in a loop, so the SDK draws nothing of its own.
func (c *screenControl) pushDark() error {
	file := filepath.Join(c.path(screenGIFDir), "dark.gif")
	if err := os.MkdirAll(c.path(screenGIFDir), 0o755); err != nil {
		return err
	}
	if !c.exists(filepath.Join(screenGIFDir, "dark.gif")) {
		img := image.NewPaletted(image.Rect(0, 0, 25, 16), color.Palette{color.Gray{0}})
		var b bytes.Buffer
		if err := gif.EncodeAll(&b, &gif.GIF{Image: []*image.Paletted{img}, Delay: []int{100}}); err != nil {
			return err
		}
		if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
			return err
		}
	}
	return c.sendDraw(screenDrawRequest{URLs: []string{c.gifURL(file)}, Endless: true})
}

func writeBlankGIF(file string) error {
	img := image.NewPaletted(image.Rect(0, 0, 25, 16), color.Palette{color.Gray{0}})
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, &gif.GIF{Image: []*image.Paletted{img}, Delay: []int{10}, LoopCount: -1}); err != nil {
		return err
	}
	return os.WriteFile(file, b.Bytes(), 0o644)
}

// showPreview plays the given screen for a few seconds even when the clock is
// Yandex's, then the live loop puts back whatever should be there.
func (c *screenControl) showPreview(ctx context.Context, request screenPreview) error {
	cfg, _, _ := c.load()
	rules := screenConfig{Version: 1, Source: "mine", Level: request.Level, Clock: *request.Clock, Picture: request.Picture}
	raw, err := json.Marshal(rules)
	if err != nil {
		return err
	}
	path := c.path(screenLiveRules)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return err
	}
	now := time.Now()
	until := now.Add(time.Duration(request.Seconds) * time.Second)
	file, err := c.renderGIF(ctx, path, now.Add(screenLiveLead), until.Add(screenLiveLead), "preview")
	if err != nil {
		return err
	}
	if err := c.sendFresh(file, false); err != nil {
		return err
	}
	c.live.mu.Lock()
	c.live.previewUntil = until.Add(screenLiveLead)
	// What was on the screen is gone; the loop restores it after the preview.
	c.live.shown = cfg.Source == "mine"
	c.live.pushedAt = time.Time{}
	c.live.mu.Unlock()
	c.setOnScreen(true, "preview")
	c.kick()
	return nil
}

// observeDialog notes Alice taking the screen: a request from the speaker
// interrupts our animation, and the reply may draw on the screen for a while.
func (c *screenControl) observeDialog(frame wire.Frame) {
	if c == nil {
		return
	}
	now := time.Now()
	quiet := time.Duration(0)
	switch {
	case frame.Client != nil:
		e := frame.Client.GetEvent()
		if e.GetVoiceInput() == nil && e.GetTextInput() == nil {
			return
		}
		quiet = screenDialogQuiet
		c.live.mu.Lock()
		c.live.cloudDrew = false
		c.live.mu.Unlock()
		c.setOnScreen(false, "dialog")
	case frame.Server != nil:
		e := frame.Server.GetEvent()
		if p := e.GetPush(); p != nil {
			var names []string
			for _, d := range p.GetDirectives() {
				names = append(names, d.GetName())
			}
			slog.Info("screen_server_push", "directives", names)
		}
		r := e.GetAliceResponse()
		if r == nil && e.GetTtsSpeak() == nil && e.GetDeferredAliceResponse() == nil {
			return
		}
		var names []string
		timerSeconds := 0.0
		for _, d := range r.GetResponse().GetDirectives() {
			names = append(names, d.GetName())
			if d.GetName() == "timer_set_directive" {
				if v, ok := d.GetPayload().AsMap()["duration"].(float64); ok {
					timerSeconds = v
				}
			}
		}
		c.activityFromDirectives(names, timerSeconds, now)
		drew := false
		for _, d := range r.GetResponse().GetDirectives() {
			if d.GetName() == "draw_led_screen" {
				drew = true
			}
		}
		c.live.mu.Lock()
		c.live.cloudDrew = c.live.cloudDrew || drew
		quiet = screenDialogQuiet
		if c.live.cloudDrew {
			quiet = screenDialogLonger
		}
		c.live.mu.Unlock()
	default:
		return
	}
	c.live.mu.Lock()
	if until := now.Add(quiet); until.After(c.live.dialogUntil) {
		c.live.dialogUntil = until
	}
	c.live.mu.Unlock()
	c.kick()
}

func (c *screenControl) liveState() map[string]any {
	c.live.mu.Lock()
	defer c.live.mu.Unlock()
	state := map[string]any{"shown": c.live.shown, "music": c.live.activity.music, "sdk_screen": c.live.sdk.screen, "timer_until": c.live.activity.timerUntil, "quiet": c.live.quiet.reason(), "clock_enabled": screenFlag(c.live.quiet.clockEnabled), "clock_shown": screenFlag(c.live.quiet.clockShown), "do_not_disturb": screenFlag(c.live.quiet.dnd), "night_mode": screenFlag(c.live.quiet.night)}
	if !c.live.pushedAt.IsZero() {
		state["pushed_at"] = c.live.pushedAt.UTC()
	}
	if c.live.errText != "" {
		state["error"] = c.live.errText
	}
	return state
}
