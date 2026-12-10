package main

import (
	"encoding/json"
	"log/slog"
	"os"
	"strings"

	endpoint "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/endpoint"
	clock "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/endpoint/capabilities/clock"
	dnd "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/endpoint/capabilities/do_not_disturb"
	nightmode "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/endpoint/capabilities/night_mode"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// screenQuiet is what the speaker says about its own screen settings: «Алиса,
// выключи часы» (ClockCapability.IsShown), «Не беспокоить» and the night mode.
// Our clock is an animation to the SDK, so it would ignore all three; Bridge
// gives the screen back (black) while any of them asks for quiet.
type screenQuiet struct {
	clockShown *bool
	dnd        *bool
	night      *bool
	// From the SDK's own clock_display_state file: the clock switch that
	// «выключи часы» flips, and whether the clock stays during «Не беспокоить».
	clockEnabled *bool
	dndClock     *bool
}

// screenClockStateFile is where the SDK keeps its LedDisplayState.
var screenClockStateFile = "/data/data/com.yandex.io.sdk/files/data/clock_display_state"

func readScreenClockState(path string) (enabled, duringDND *bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil
	}
	var state struct {
		ClockEnabled       *bool `json:"clockEnabled"`
		ShowClockDuringDnd *bool `json:"showClockDuringDnd"`
	}
	if json.Unmarshal(raw, &state) != nil {
		return nil, nil
	}
	return state.ClockEnabled, state.ShowClockDuringDnd
}

func (q screenQuiet) reason() string {
	switch {
	case q.clockEnabled != nil && !*q.clockEnabled:
		return "clock_off"
	case q.clockEnabled == nil && q.clockShown != nil && !*q.clockShown:
		return "clock_off"
	case q.dnd != nil && *q.dnd && (q.dndClock == nil || !*q.dndClock):
		return "do_not_disturb"
	case q.night != nil && *q.night:
		return "night_mode"
	}
	return ""
}

func screenFlag(v *bool) any {
	if v == nil {
		return "unknown"
	}
	return *v
}

// quietPart reads one capability; ok is false for capabilities about something else.
func quietPart(cap *anypb.Any, holder *endpoint.TAnyCapabilityHolder, q *screenQuiet) bool {
	var (
		c clock.TClockCapability
		d dnd.TDoNotDisturbCapability
		n nightmode.TNightModeCapability
	)
	unpack := func(m proto.Message, kind endpoint.TCapability_ECapabilityType) bool {
		if cap != nil {
			return cap.MessageIs(m) && cap.UnmarshalTo(m) == nil
		}
		return holder.GetCapabilityType() == kind && proto.Unmarshal(holder.GetRawCapability(), m) == nil
	}
	switch {
	case unpack(&c, endpoint.TCapability_ClockCapabilityType):
		if c.GetState() == nil {
			return false
		}
		v := c.GetState().GetIsShown()
		q.clockShown = &v
	case unpack(&d, endpoint.TCapability_DoNotDisturbCapabilityType):
		if d.GetState() == nil {
			return false
		}
		v := d.GetState().GetIsDoNotDisturbEnabled()
		q.dnd = &v
	case unpack(&n, endpoint.TCapability_NightModeCapabilityType):
		if n.GetState() == nil {
			return false
		}
		v := n.GetState().GetEnabled()
		q.night = &v
	default:
		return false
	}
	return true
}

// observeQuiet merges what one frame said and wakes the screen loop on a change.
func (c *screenControl) observeQuiet(part screenQuiet, source string) {
	c.live.mu.Lock()
	was := c.live.quiet
	now := was
	if part.clockShown != nil {
		now.clockShown = part.clockShown
	}
	if part.dnd != nil {
		now.dnd = part.dnd
	}
	if part.night != nil {
		now.night = part.night
	}
	if part.clockEnabled != nil {
		now.clockEnabled = part.clockEnabled
	}
	if part.dndClock != nil {
		now.dndClock = part.dndClock
	}
	changed := screenFlag(was.clockShown) != screenFlag(now.clockShown) || screenFlag(was.dnd) != screenFlag(now.dnd) || screenFlag(was.night) != screenFlag(now.night) ||
		screenFlag(was.clockEnabled) != screenFlag(now.clockEnabled) || screenFlag(was.dndClock) != screenFlag(now.dndClock)
	c.live.quiet = now
	c.live.mu.Unlock()
	if !changed {
		return
	}
	slog.Info("screen_quiet_state", "source", source, "clock_enabled", screenFlag(now.clockEnabled), "clock_shown", screenFlag(now.clockShown),
		"do_not_disturb", screenFlag(now.dnd), "clock_during_dnd", screenFlag(now.dndClock), "night_mode", screenFlag(now.night), "quiet", now.reason())
	if source != "file" {
		c.kick()
	}
}

// quietReason rereads the SDK's clock file and says why our clock must stay dark.
func (c *screenControl) quietReason() string {
	if enabled, duringDND := readScreenClockState(screenClockStateFile); enabled != nil || duringDND != nil {
		c.observeQuiet(screenQuiet{clockEnabled: enabled, dndClock: duringDND}, "file")
	}
	c.live.mu.Lock()
	defer c.live.mu.Unlock()
	return c.live.quiet.reason()
}

// screenAnimationHolder says whether an endpoint has a screen: the speaker
// itself, not a lamp or another device in the same home.
func screenAnimationHolder(caps []*anypb.Any, holders []*endpoint.TAnyCapabilityHolder) bool {
	for _, cap := range caps {
		if strings.HasSuffix(cap.GetTypeUrl(), "TAnimationCapability") {
			return true
		}
	}
	for _, h := range holders {
		if h.GetCapabilityType() == endpoint.TCapability_AnimationCapabilityType {
			return true
		}
	}
	return false
}
