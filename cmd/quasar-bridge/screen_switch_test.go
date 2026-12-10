package main

import (
	"testing"

	endpoint "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/endpoint"
	animation "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/endpoint/capabilities/animation"
	"google.golang.org/protobuf/proto"

	"quasarbridge/internal/wire"
)

func TestScreenSwitchFrame(t *testing.T) {
	raw, err := screenSwitchFrame("disable_screen", "led_screen")
	if err != nil {
		t.Fatal(err)
	}
	frame := wire.Decode(raw, wire.ServerToClient)
	p := frame.Server.GetEvent().GetPush()
	if p == nil || len(p.GetDirectives()) != 1 || len(p.GetPushIds()) != 1 {
		t.Fatalf("push = %v", p)
	}
	d := p.GetDirectives()[0]
	if d.GetName() != "disable_screen" || d.GetType() != "client_action" || d.GetPayload().AsMap()["guid"] != "led_screen" {
		t.Fatalf("directive = %v", d)
	}
}

func TestScreenAnimationCapability(t *testing.T) {
	value := &animation.TAnimationCapability{
		Parameters: &animation.TAnimationCapability_TParameters{Screens: []*animation.TAnimationCapability_TScreen{
			{Guid: "ring", ScreenType: animation.TAnimationCapability_TScreen_EScreenType(1)},
			{Guid: "front", ScreenType: animation.TAnimationCapability_TScreen_LedScreen},
		}},
		State: &animation.TAnimationCapability_TState{ScreenStatesMap: []*animation.TAnimationCapability_TState_ScreenStatesMapEntry{
			{Key: "ring", Value: &animation.TAnimationCapability_TState_TScreenState{Enabled: true}},
			{Key: "front", Value: &animation.TAnimationCapability_TState_TScreenState{Enabled: false}},
		}},
	}
	raw, err := proto.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	c := &screenControl{dir: t.TempDir()}
	c.animationCapability(nil, &endpoint.TAnyCapabilityHolder{CapabilityType: endpoint.TCapability_AnimationCapabilityType, RawCapability: raw})
	state := c.switchState()
	if state["guid"] != "front" || state["enabled"] != false || state["connected"] != false {
		t.Fatalf("state = %v", state)
	}
	// A second report without the screen list must not replace the guid.
	other, _ := proto.Marshal(&animation.TAnimationCapability{State: &animation.TAnimationCapability_TState{ScreenStatesMap: []*animation.TAnimationCapability_TState_ScreenStatesMapEntry{
		{Key: "ring", Value: &animation.TAnimationCapability_TState_TScreenState{Enabled: true}},
	}}})
	c.animationCapability(nil, &endpoint.TAnyCapabilityHolder{CapabilityType: endpoint.TCapability_AnimationCapabilityType, RawCapability: other})
	if state := c.switchState(); state["guid"] != "front" || state["enabled"] != false {
		t.Fatalf("after a list-less report: %v", state)
	}
	if err := c.sendSwitch("enable_screen"); err != errScreenOffline {
		t.Fatalf("offline send = %v", err)
	}
}

func TestScreenDrawFrame(t *testing.T) {
	c := &screenControl{dir: t.TempDir()}
	if err := c.sendDraw(screenDrawRequest{}); err == nil {
		t.Fatal("empty draw accepted")
	}
	if err := c.sendDraw(screenDrawRequest{URLs: []string{"https://example.test/a.gif"}, Endless: true}); err != errScreenOffline {
		t.Fatalf("offline draw = %v", err)
	}
	if c.wantDisabled() {
		t.Fatal("Bridge must never turn the SDK screen off by itself")
	}
}
