package main

import (
	"log/slog"
	"time"

	device "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/common/device_state"
	alice_request "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/events/alice_request"
	"google.golang.org/protobuf/proto"
)

// Screen scenarios: what the screen shows while something else is going on.
// While our endless picture plays, the SDK keeps it and never switches to its
// own music waves or timer countdown, so Bridge steps aside for them.
const (
	screenSceneMusic = "music" // music is playing
	screenSceneTimer = "timer" // a timer is counting down or ringing

	screenModeYandex = "yandex" // give the screen back to Yandex
	screenModeClock  = "clock"  // keep showing my clock as usual
	screenModeOff    = "off"    // keep the screen dark
)

var screenSceneDefaults = map[string]string{
	screenSceneMusic: screenModeYandex,
	screenSceneTimer: screenModeYandex,
}

// screenTimerTail covers the ringing after a timer runs out.
const screenTimerTail = 40 * time.Second

type screenActivity struct {
	music      bool
	timerUntil time.Time
}

func (c screenConfig) sceneMode(name string) string {
	if mode := c.Scenarios[name]; mode != "" {
		return mode
	}
	return screenSceneDefaults[name]
}

// activeScene says which scenario is on now, its mode and when it ends.
func (c *screenControl) activeScene(cfg screenConfig, now time.Time) (string, string, time.Time) {
	c.live.mu.Lock()
	a := c.live.activity
	c.live.mu.Unlock()
	switch {
	case now.Before(a.timerUntil):
		return screenSceneTimer, cfg.sceneMode(screenSceneTimer), a.timerUntil
	case a.music:
		return screenSceneMusic, cfg.sceneMode(screenSceneMusic), time.Time{}
	}
	return "", "", time.Time{}
}

func (c *screenControl) setActivity(change func(*screenActivity), why string) {
	c.live.mu.Lock()
	was := c.live.activity
	change(&c.live.activity)
	now := c.live.activity
	c.live.mu.Unlock()
	if was.music == now.music && was.timerUntil.Equal(now.timerUntil) {
		return
	}
	slog.Info("screen_activity", "why", why, "music", now.music, "timer_until", now.timerUntil)
	c.kick()
}

// activityFromRequest reads the speaker's own report: the player and the timers.
func (c *screenControl) activityFromRequest(req *alice_request.TAliceRequestProto, now time.Time) {
	r := req.GetRequest()
	state := r.GetDeviceState()
	if state == nil {
		raw := r.GetDeviceStateRaw()
		if len(raw) == 0 || len(raw) > 1<<20 {
			return
		}
		state = new(device.TDeviceState)
		if proto.Unmarshal(raw, state) != nil {
			return
		}
	}
	player := state.GetAudioPlayer().GetPlayerState().String()
	music := player == "Playing" || player == "Buffering"
	var until time.Time
	for _, t := range state.GetTimers().GetActiveTimers() {
		end := time.Time{}
		switch {
		case t.GetCurrentlyPlaying():
			end = now.Add(screenTimerTail)
		case !t.GetPaused():
			end = now.Add(time.Duration(t.GetRemaining())*time.Second + screenTimerTail)
		}
		if end.After(until) {
			until = end
		}
	}
	c.setActivity(func(a *screenActivity) { a.music, a.timerUntil = music, until }, "request")
}

// activityFromDirectives reads Alice's reply: music started or stopped, a timer set.
func (c *screenControl) activityFromDirectives(names []string, timerSeconds float64, now time.Time) {
	c.setActivity(func(a *screenActivity) {
		for _, name := range names {
			switch name {
			case "audio_play":
				a.music = true
			case "player_pause", "audio_stop", "clear_queue":
				a.music = false
			case "timer_stop_directive":
				a.timerUntil = time.Time{}
			case "timer_set_directive":
				if timerSeconds > 0 {
					end := now.Add(time.Duration(timerSeconds*float64(time.Second)) + screenTimerTail)
					if end.After(a.timerUntil) {
						a.timerUntil = end
					}
				}
			}
		}
	}, "reply")
}
