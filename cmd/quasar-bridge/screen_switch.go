package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	environment "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/common/environment_state"
	directives "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/directives"
	header "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/events/common/event_header"
	push "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/events/push"
	server "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/protocol/server"
	endpoint "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/endpoint"
	animation "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/endpoint/capabilities/animation"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"

	"quasarbridge/internal/bridge"
	"quasarbridge/internal/wire"
)

// The SDK has its own switch for the LED screen: the disable_screen and
// enable_screen directives of the animation capability. While the screen is
// disabled the SDK stops writing to fb4 at all, so screen-painter is the only
// writer and nothing flickers. Bridge sends them as a server push on the
// speaker's open connection, the same way the cloud sends pushes.

const (
	screenSwitchHold  = time.Minute      // a manual switch from the panel holds this long
	screenSwitchEvery = 15 * time.Second // how often Bridge checks the wanted state
	screenResendAfter = 20 * time.Second // the same directive is not repeated sooner
)

type screenLink struct {
	ctx  context.Context
	down bridge.Sender
}

type screenSwitch struct {
	mu       sync.Mutex
	links    []*screenLink
	guid     string
	enabled  *bool // the Yandex screen as the speaker last reported it
	sent     string
	sentAt   time.Time
	manualTo time.Time
	errText  string
}

// attach remembers a speaker connection for as long as it is open.
func (c *screenControl) attach(ctx context.Context, down bridge.Sender) {
	if c == nil || down == nil {
		return
	}
	link := &screenLink{ctx: ctx, down: down}
	c.sw.mu.Lock()
	c.sw.links = append(c.sw.links, link)
	c.sw.sent = "" // a new connection may be a restarted SDK with the screen on again
	c.sw.mu.Unlock()
	c.live.mu.Lock()
	c.live.pushedAt = time.Time{} // whatever we drew is gone after a reconnect
	c.live.mu.Unlock()
	c.setOnScreen(false, "connect")
	go func() {
		select {
		case <-ctx.Done():
		case <-time.After(4 * time.Second):
			c.enforce("connect")
			c.kick()
			<-ctx.Done()
		}
		c.sw.mu.Lock()
		c.sw.links = slices.DeleteFunc(c.sw.links, func(l *screenLink) bool { return l == link })
		c.sw.mu.Unlock()
	}()
}

// run keeps the SDK screen switch in step with screen.json and screen-painter.
func (c *screenControl) run(ctx context.Context) {
	if c == nil {
		return
	}
	tick := time.NewTicker(screenSwitchEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			c.enforce("tick")
		}
	}
}

// wantDisabled says whether the SDK should keep off the screen: only while
// the clock is "mine" and screen-painter is alive to draw it.
// wantDisabled is always false: tested on the speaker 2026-12-10,
// disable_screen also turns off the LED ring and does not stop the SDK's idle
// screen writes, so it cannot give the screen to screen-painter. Bridge only
// turns the screen back on if it was ever turned off.
func (c *screenControl) wantDisabled() bool { return false }

func (c *screenControl) enforce(reason string) {
	if c == nil {
		return
	}
	disable := c.wantDisabled()
	name := "enable_screen"
	if disable {
		name = "disable_screen"
	}
	c.sw.mu.Lock()
	now := time.Now()
	reported := c.sw.enabled
	skip := now.Before(c.sw.manualTo) ||
		(reported != nil && *reported == !disable && c.sw.sent == name) ||
		(c.sw.sent == name && now.Sub(c.sw.sentAt) < screenResendAfter) ||
		// Nothing to undo: Bridge never turned the screen off and the speaker does not say it is off.
		(!disable && c.sw.sent == "" && (reported == nil || *reported)) ||
		(reported != nil && *reported == !disable && reason == "tick")
	c.sw.mu.Unlock()
	if skip {
		return
	}
	if err := c.sendSwitch(name); err != nil && !errors.Is(err, errScreenOffline) {
		slog.Warn("screen_switch_failed", "directive", name, "reason", reason, "error", err.Error())
	}
}

var errScreenOffline = errors.New("the speaker is not connected to Bridge")

func (c *screenControl) liveLink() *screenLink {
	c.sw.mu.Lock()
	defer c.sw.mu.Unlock()
	for i := len(c.sw.links) - 1; i >= 0; i-- {
		if c.sw.links[i].ctx.Err() == nil {
			return c.sw.links[i]
		}
	}
	return nil
}

func (c *screenControl) sendFrame(frame []byte, name, detail string) error {
	link := c.liveLink()
	if link == nil {
		return errScreenOffline
	}
	ctx, cancel := context.WithTimeout(link.ctx, 3*time.Second)
	defer cancel()
	if err := link.down(ctx, websocket.MessageBinary, frame); err != nil {
		return err
	}
	slog.Info("screen_push_sent", "directive", name, "detail", detail)
	return nil
}

func (c *screenControl) sendSwitch(name string) error {
	c.sw.mu.Lock()
	guid := c.sw.guid
	if guid == "" {
		guid = os.Getenv("QUASAR_SCREEN_GUID")
	}
	var link *screenLink
	for i := len(c.sw.links) - 1; i >= 0; i-- {
		if c.sw.links[i].ctx.Err() == nil {
			link = c.sw.links[i]
			break
		}
	}
	c.sw.mu.Unlock()
	if link == nil {
		return errScreenOffline
	}
	if guid == "" {
		return errors.New("the speaker has not reported its screen yet: say anything to Alice and try again")
	}
	frame, err := screenSwitchFrame(name, guid)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(link.ctx, 3*time.Second)
	defer cancel()
	err = link.down(ctx, websocket.MessageBinary, frame)
	c.sw.mu.Lock()
	if err == nil {
		c.sw.sent, c.sw.sentAt, c.sw.errText = name, time.Now(), ""
	} else {
		c.sw.errText = err.Error()
	}
	c.sw.mu.Unlock()
	if err == nil {
		slog.Info("screen_switch_sent", "directive", name, "guid", guid)
	}
	return err
}

func screenSwitchFrame(name, guid string) ([]byte, error) {
	payload, err := structpb.NewStruct(map[string]any{"guid": guid})
	if err != nil {
		return nil, err
	}
	d := &directives.TDirective{Type: "client_action", Name: name, AnalyticsType: name, IsLedSilent: true, PayloadType: &directives.TDirective_Payload{Payload: payload}}
	return screenPushFrame(d)
}

func screenPushFrame(d *directives.TDirective) ([]byte, error) {
	id := screenID()
	m := &server.TServerMessage{Message: &server.TServerMessage_Event{Event: &server.TServerMessage_TEvent{
		Header: &header.TEventHeader{MessageId: screenID()},
		Event:  &server.TServerMessage_TEvent_Push{Push: &push.TPush{PushIds: []string{id}, Directives: []*directives.TDirective{d}}},
	}}}
	return wire.Frame{Server: m, Prefix: []byte("AAPI")}.Marshal()
}

func screenID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// setYandexScreen is the manual switch on the panel. It holds for a minute so
// the automatic check does not undo it straight away.
func (c *screenControl) setYandexScreen(enabled bool) (map[string]any, error) {
	name := "disable_screen"
	if enabled {
		name = "enable_screen"
	}
	if err := c.sendSwitch(name); err != nil {
		return nil, err
	}
	c.sw.mu.Lock()
	c.sw.manualTo = time.Now().Add(screenSwitchHold)
	c.sw.mu.Unlock()
	return c.state()
}

func (c *screenControl) switchState() map[string]any {
	c.sw.mu.Lock()
	defer c.sw.mu.Unlock()
	online := slices.ContainsFunc(c.sw.links, func(l *screenLink) bool { return l.ctx.Err() == nil })
	state := map[string]any{"connected": online, "guid": c.sw.guid, "sent": c.sw.sent}
	if c.sw.enabled != nil {
		state["enabled"] = *c.sw.enabled
	}
	if !c.sw.sentAt.IsZero() {
		state["sent_at"] = c.sw.sentAt.UTC()
	}
	if c.sw.errText != "" {
		state["error"] = c.sw.errText
	}
	return state
}

// observeClient reads the LED screen guid and its on/off state from the
// animation capability the speaker reports with its requests.
func (c *screenControl) observeClient(frame wire.Frame) {
	if c == nil || frame.Client == nil {
		return
	}
	e := frame.Client.GetEvent()
	if e == nil {
		return
	}
	if update := e.GetCapabilityUpdateState(); update != nil {
		// Which states the speaker reports on its own (music, timers, alarms…).
		kind := update.GetAnyCapability().GetCapabilityType().String()
		if update.GetCapability() != nil {
			kind = update.GetCapability().GetTypeUrl()
		}
		slog.Info("screen_capability_update", "kind", kind, "bytes", proto.Size(update))
		c.animationCapability(update.GetCapability(), update.GetAnyCapability())
		var q screenQuiet
		if quietPart(update.GetCapability(), nil, &q) || quietPart(nil, update.GetAnyCapability(), &q) {
			c.observeQuiet(q, "update")
		}
	}
	req := e.GetVoiceInput()
	if req == nil {
		req = e.GetTextInput()
	}
	if req == nil {
		return
	}
	c.activityFromRequest(req, time.Now())
	env := req.GetRequest().GetEnvironmentState()
	if raw := req.GetRequest().GetEnvironmentStateRaw(); len(raw) > 0 {
		env = new(environment.TEnvironmentState)
		if proto.Unmarshal(raw, env) != nil {
			return
		}
	}
	for _, ep := range env.GetEndpoints() {
		for _, cap := range ep.GetCapabilities() {
			c.animationCapability(cap, nil)
		}
		for _, cap := range ep.GetAnyCapabilities() {
			c.animationCapability(nil, cap)
		}
		// The state lists every speaker in the home; only this one's own
		// endpoint says anything about this screen.
		if self := req.GetApplication().GetDeviceId(); self != "" && ep.GetId() != self {
			continue
		}
		if !screenAnimationHolder(ep.GetCapabilities(), ep.GetAnyCapabilities()) {
			continue
		}
		var q screenQuiet
		for _, cap := range ep.GetCapabilities() {
			quietPart(cap, nil, &q)
		}
		for _, cap := range ep.GetAnyCapabilities() {
			quietPart(nil, cap, &q)
		}
		c.observeQuiet(q, "request")
	}
}

func (c *screenControl) animationCapability(cap *anypb.Any, holder *endpoint.TAnyCapabilityHolder) {
	var value animation.TAnimationCapability
	switch {
	case cap != nil && cap.MessageIs(&value):
		if cap.UnmarshalTo(&value) != nil {
			return
		}
	case holder.GetCapabilityType() == endpoint.TCapability_AnimationCapabilityType:
		if proto.Unmarshal(holder.GetRawCapability(), &value) != nil {
			return
		}
	default:
		return
	}
	// Only the LedScreen type is the 25x16 front screen; Oknix and Ring are
	// other LED devices and must stay with Alice.
	guid := ""
	var all []string
	for _, s := range value.GetParameters().GetScreens() {
		all = append(all, s.GetGuid()+":"+s.GetScreenType().String())
		if guid == "" && s.GetScreenType() == animation.TAnimationCapability_TScreen_LedScreen {
			guid = s.GetGuid()
		}
	}
	c.sw.mu.Lock()
	known := cmp.Or(guid, c.sw.guid)
	c.sw.mu.Unlock()
	var enabled *bool
	for _, entry := range value.GetState().GetScreenStatesMap() {
		if known != "" && entry.GetKey() == known {
			on := entry.GetValue().GetEnabled()
			enabled = &on
		}
	}
	c.sw.mu.Lock()
	changed := (guid != "" && guid != c.sw.guid) || (enabled != nil && (c.sw.enabled == nil || *c.sw.enabled != *enabled))
	if guid != "" {
		c.sw.guid = guid
	}
	if enabled != nil {
		c.sw.enabled = enabled
	}
	c.sw.mu.Unlock()
	if changed || (len(all) > 0 && guid == "") {
		attrs := []any{"guid", known, "screens", all}
		if enabled != nil {
			attrs = append(attrs, "enabled", *enabled)
		}
		slog.Info("screen_capability", attrs...)
	}
}

// sendDraw asks the SDK to play GIFs on the front screen with its own
// draw_led_screen directive, the way the cloud does.
func (c *screenControl) sendDraw(request screenDrawRequest) error {
	if len(request.URLs) == 0 || len(request.URLs) > 8 {
		return errors.New("draw needs 1 to 8 image URLs")
	}
	seq := make([]any, 0, len(request.URLs))
	for i, link := range request.URLs {
		item := map[string]any{"frontal_led_image": link}
		if request.Endless && i == len(request.URLs)-1 {
			item["endless"] = true
		}
		seq = append(seq, item)
	}
	payload, err := structpb.NewStruct(map[string]any{"animation_sequence": seq, "till_end_of_speech": request.TillEndOfSpeech})
	if err != nil {
		return err
	}
	d := &directives.TDirective{Type: "client_action", Name: "draw_led_screen", AnalyticsType: "draw_led_screen", PayloadType: &directives.TDirective_Payload{Payload: payload}}
	frame, err := screenPushFrame(d)
	if err != nil {
		return err
	}
	return c.sendFrame(frame, "draw_led_screen", strings.Join(request.URLs, " "))
}

type screenDrawRequest struct {
	URLs            []string `json:"urls"`
	Endless         bool     `json:"endless"`
	TillEndOfSpeech bool     `json:"till_end_of_speech"`
}
