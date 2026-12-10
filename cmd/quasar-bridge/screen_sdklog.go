package main

import (
	"bufio"
	"context"
	"log/slog"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"time"
)

// The SDK logs every change of what plays on the ring and the screen:
//
//	[device_state_handler.cpp:901] Playing (ring - screen): 1 - 32
//
// Screen 1 is idle (its clock), 6 listening, 8 thinking, 7 speaking or a
// picture from the cloud (ours too), 32 the music waves, 12 a ringing timer.
// Bridge follows this log so it does not have to guess when Alice is done:
// the clock comes back as soon as the SDK is idle, and music started or
// paused from the app or the buttons is seen as well.
const (
	sdkScreenIdle  = 1
	sdkScreenMusic = 32
)

var (
	screenSDKLogCommand = []string{"/system/bin/logcat", "-T", "1", "-v", "brief", "-s", "quark-native:I"}
	screenSDKLine       = regexp.MustCompile(`Playing \(ring - screen\): (\d+) - (\d+)`)
	// Music comes back on screen about 0.8 s after idle: while music may
	// resume, wait for it before taking the screen.
	screenSDKIdleSettle = 1500 * time.Millisecond
	// Nothing should follow (no music, no timer): the SDK's own clock shows
	// while idle, so ours replaces it almost at once.
	screenSDKIdleQuick = 150 * time.Millisecond
)

type screenSDK struct {
	screen int
	at     time.Time
}

func parseSDKScreenLine(line string) (ring, screen int, ok bool) {
	m := screenSDKLine.FindStringSubmatch(line)
	if m == nil {
		return 0, 0, false
	}
	ring, _ = strconv.Atoi(m[1])
	screen, _ = strconv.Atoi(m[2])
	return ring, screen, true
}

// watchSDK follows the SDK log for as long as Bridge runs on the speaker.
func (c *screenControl) watchSDK(ctx context.Context) {
	if c == nil {
		return
	}
	if _, err := os.Stat(screenSDKLogCommand[0]); err != nil {
		return // not on the speaker
	}
	for ctx.Err() == nil {
		if err := c.followSDKLog(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("screen_sdk_log_failed", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func (c *screenControl) followSDKLog(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, screenSDKLogCommand[0], screenSDKLogCommand[1:]...)
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	started := time.Now()
	scan := bufio.NewScanner(out)
	for scan.Scan() {
		_, screen, ok := parseSDKScreenLine(scan.Text())
		// logcat first prints the last old line: only what happens from now counts.
		if !ok || time.Since(started) < 500*time.Millisecond {
			continue
		}
		c.observeSDK(screen, time.Now())
	}
	return cmd.Wait()
}

func (c *screenControl) observeSDK(screen int, now time.Time) {
	c.live.mu.Lock()
	changed := c.live.sdk.screen != screen
	c.live.sdk = screenSDK{screen: screen, at: now}
	c.live.mu.Unlock()
	if changed {
		slog.Info("screen_sdk_state", "screen", screen)
	}
	switch screen {
	case sdkScreenMusic:
		c.setActivity(func(a *screenActivity) { a.music = true }, "sdk")
	case sdkScreenIdle:
		c.live.mu.Lock()
		busy := c.live.activity.music || now.Before(c.live.activity.timerUntil)
		c.live.mu.Unlock()
		settle := screenSDKIdleQuick
		if busy {
			settle = screenSDKIdleSettle
		}
		time.AfterFunc(settle, func() { c.sdkIdle(now) })
	}
}

// sdkIdle runs when the SDK went idle at "at" and stayed so: Alice is done,
// no music plays and no timer rings, so the clock can come back right away.
func (c *screenControl) sdkIdle(at time.Time) {
	c.live.mu.Lock()
	still := c.live.sdk.screen == sdkScreenIdle && c.live.sdk.at.Equal(at)
	if still {
		c.live.dialogUntil = time.Time{}
		c.live.cloudDrew = false
	}
	c.live.mu.Unlock()
	if !still {
		return
	}
	c.setActivity(func(a *screenActivity) {
		a.music = false
		// A timer that has run out rang already; one still counting is kept.
		if !a.timerUntil.IsZero() && at.After(a.timerUntil.Add(-screenTimerTail)) {
			a.timerUntil = time.Time{}
		}
	}, "sdk")
	c.kick()
}
