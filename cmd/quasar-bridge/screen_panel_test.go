package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	directives "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/directives"
	response "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/events/alice_response"
	server "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/protocol/server"
	"google.golang.org/protobuf/types/known/structpb"

	"quasarbridge/internal/wire"
)

func screenTestGIF(t *testing.T) []byte {
	t.Helper()
	palette := color.Palette{color.Black, color.White, color.Gray{Y: 128}}
	var g gif.GIF
	for i, level := range []uint8{1, 2} {
		frame := image.NewPaletted(image.Rect(0, 0, 25, 16), palette)
		frame.SetColorIndex(i, 0, level)
		g.Image = append(g.Image, frame)
		g.Delay = append(g.Delay, 4)
	}
	var out bytes.Buffer
	if err := gif.EncodeAll(&out, &g); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestScreenConfigNormalize(t *testing.T) {
	cfg, err := screenConfig{Clock: screenClock{Hour24: true}}.normalize()
	if err != nil || !reflect.DeepEqual(cfg, screenDefaults()) {
		t.Fatalf("empty rules = %+v, %v; want defaults", cfg, err)
	}
	for _, bad := range []screenConfig{
		{Source: "alice"}, {Level: 101}, {Clock: screenClock{Face: "comic"}}, {Clock: screenClock{Colon: "fast"}}, {Version: 2},
	} {
		if _, err := bad.normalize(); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

func TestScreenGIFDecode(t *testing.T) {
	anim, err := decodeScreenGIF(screenTestGIF(t))
	if err != nil {
		t.Fatal(err)
	}
	if anim.W != 25 || anim.H != 16 || len(anim.Frames) != 2 || anim.Frames[0].MS != 40 {
		t.Fatalf("animation = %dx%d, %d frames, %d ms", anim.W, anim.H, len(anim.Frames), anim.Frames[0].MS)
	}
	px, _ := base64.StdEncoding.DecodeString(anim.Frames[1].PX)
	// The second frame is opaque: its black pixel covers the first frame's white one.
	if len(px) != 400 || px[0] != 0 || px[1] < 120 || px[1] > 135 {
		t.Fatalf("second frame starts with %v", px[:3])
	}
}

func TestScreenImagePaths(t *testing.T) {
	sdk := t.TempDir()
	c := &screenControl{dir: t.TempDir(), sdk: sdk}
	cached := filepath.Join(sdk, screenGIFCache, "3.367.25", "https:,,static-alice.s3.yandex.net,led-production,player,pause.gif")
	builtin := filepath.Join(sdk, screenBuiltinGIFs, "media", "25x16_Pause.gif")
	for _, file := range []string{cached, builtin} {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, screenTestGIF(t), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := c.imagePath("yandex", "https://static-alice.s3.yandex.net/led-production/player/pause.gif"); err != nil || got != cached {
		t.Errorf("cloud picture = %q, %v", got, err)
	}
	if got, err := c.imagePath("builtin", "media/25x16_Pause.gif"); err != nil || got != builtin {
		t.Errorf("builtin = %q, %v", got, err)
	}
	if got, err := c.imagePath("builtin", "../../system/quasar.cfg"); err == nil {
		t.Errorf("escaped to %q", got)
	}
	if got, err := c.imagePath("builtin", "../../../../etc/passwd.gif"); err == nil && !bytes.HasPrefix([]byte(got), []byte(filepath.Join(sdk, screenBuiltinGIFs))) {
		t.Errorf("escaped to %q", got)
	}
	if _, err := c.imagePath("yandex", "file:///data/x.gif"); err == nil {
		t.Error("file link accepted")
	}
	if names := c.builtin(); len(names) != 1 || names[0] != "media/25x16_Pause.gif" {
		t.Errorf("builtin list = %v", names)
	}
}

func TestScreenImageName(t *testing.T) {
	for link, want := range map[string]string{
		"https://static-alice.s3.yandex.net/led-production/weather/v1.4/clouds.gif":         "weather/clouds",
		"https://static-alice.s3.yandex.net/led-production/weather/v1.4/temperature/-2.gif": "weather/temperature/-2",
		"https://static-alice.s3.yandex.net/led-production/player/pause.gif":                "player/pause",
	} {
		if got := screenImageName(link); got != want {
			t.Errorf("%s = %q, want %q", link, got, want)
		}
	}
}

func TestScreenObserve(t *testing.T) {
	payload, err := structpb.NewStruct(map[string]any{"animation_sequence": []any{map[string]any{"frontal_led_image": "https://static-alice.s3.yandex.net/led-production/player/pause.gif"}}})
	if err != nil {
		t.Fatal(err)
	}
	frame := wire.Frame{Server: screenTestResponse(payload)}
	c := &screenControl{}
	c.observe(frame)
	c.observe(frame)
	seen := c.seenList()
	if len(seen) != 1 || seen[0].Count != 2 || seen[0].Name != "player/pause" {
		t.Fatalf("seen = %+v", seen)
	}
}

func screenTestResponse(payload *structpb.Struct) *server.TServerMessage {
	d := []*directives.TDirective{
		{Type: "client_action", Name: "tts_play_placeholder"},
		{Type: "client_action", Name: "draw_led_screen", PayloadType: &directives.TDirective_Payload{Payload: payload}},
	}
	return &server.TServerMessage{Message: &server.TServerMessage_Event{Event: &server.TServerMessage_TEvent{
		Event: &server.TServerMessage_TEvent_AliceResponse{AliceResponse: &response.TAliceResponseProto{Response: &response.TAliceResponseProto_TResponse{Directives: d}}},
	}}}
}

func screenTestFrame(value byte) screenFrame {
	px := bytes.Repeat([]byte{value}, 400)
	return screenFrame{MS: 120, PX: base64.StdEncoding.EncodeToString(px)}
}

func TestScreenItemNormalize(t *testing.T) {
	item, err := screenItem{ID: "flowers", Name: "  Цветы ", Clock: screenClock{Hide: true, DX: -4, DY: 3, Size: "l"}, Picture: screenPicture{Frames: []screenFrame{{PX: screenTestFrame(9).PX}}}}.normalize()
	if err != nil || item.Name != "Цветы" || item.Picture.Frames[0].MS != 100 || item.Clock.Face != "classic" || !item.Clock.Hide {
		t.Fatalf("item = %+v, %v", item, err)
	}
	if _, err := (screenItem{ID: "a", Name: "x", Clock: screenClock{Face: "tall", Size: "s"}}).normalize(); err != nil {
		t.Fatalf("a size the face lacks must be kept: %v", err)
	}
	tooMany := make([]screenFrame, screenFramesMax+1)
	for i := range tooMany {
		tooMany[i] = screenTestFrame(1)
	}
	for _, bad := range []screenItem{
		{ID: "Bad id", Name: "x"}, {ID: "a", Name: ""}, {ID: "a", Name: strings.Repeat("я", 41)},
		{ID: "a", Name: "x", Clock: screenClock{DX: 25}}, {ID: "a", Name: "x", Clock: screenClock{DY: -16}},
		{ID: "a", Name: "x", Clock: screenClock{Size: "xl"}},
		{ID: "a", Name: "x", Picture: screenPicture{Frames: []screenFrame{{MS: 100, PX: "AAAA"}}}},
		{ID: "a", Name: "x", Picture: screenPicture{Frames: []screenFrame{{MS: 5, PX: screenTestFrame(1).PX}}}},
		{ID: "a", Name: "x", Picture: screenPicture{Frames: tooMany}},
	} {
		if _, err := bad.normalize(); err == nil {
			t.Errorf("%.80v accepted", bad)
		}
	}
}

func TestScreenLibrarySave(t *testing.T) {
	c := &screenControl{dir: t.TempDir(), sdk: t.TempDir()}
	// An empty library offers the plain clock from screen.json.
	state, _ := c.state()
	if list := state["screens"].([]screenSummary); len(list) != 1 || list[0].ID != "clock" || state["config"].(screenConfig).Screen != "clock" {
		t.Fatalf("starter = %+v", state["screens"])
	}
	flowers := screenItem{ID: "flowers", Name: "Цветы", Clock: screenClock{DX: 3}, Picture: screenPicture{Frames: []screenFrame{screenTestFrame(40), screenTestFrame(80)}}}
	clock := screenItem{ID: "clock", Name: "Часы", Clock: screenClock{Face: "bold"}}
	_, err := c.save(screenSave{Config: screenConfig{Source: "mine", Screen: "flowers"}, Screens: []screenItem{clock, flowers}})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := c.load()
	if err != nil || cfg.Screen != "flowers" || cfg.Clock.DX != 3 || cfg.Picture == nil || len(cfg.Picture.Frames) != 2 {
		t.Fatalf("screen.json = %+v, %v", cfg, err)
	}
	state, _ = c.state()
	list := state["screens"].([]screenSummary)
	if len(list) != 2 || list[0].ID != "clock" || list[1].Frames != 2 || list[1].Thumb == "" || state["config"].(screenConfig).Picture != nil {
		t.Fatalf("library = %+v", list)
	}
	if item, err := c.screenItemByID("flowers"); err != nil || len(item.Picture.Frames) != 2 {
		t.Fatalf("item = %+v, %v", item, err)
	}
	// Editing a screen keeps its place in the list.
	flowers.Name = "Розы"
	if _, err := c.save(screenSave{Config: screenConfig{Source: "mine", Screen: "flowers"}, Screens: []screenItem{flowers}}); err != nil {
		t.Fatal(err)
	}
	if list := must(c.state())["screens"].([]screenSummary); list[1].Name != "Розы" {
		t.Fatalf("renamed library = %+v", list)
	}
	// The active screen cannot be deleted; switching first works in one save.
	if _, err := c.save(screenSave{Config: screenConfig{Source: "mine", Screen: "flowers"}, Delete: []string{"flowers"}}); err == nil {
		t.Fatal("deleting the active screen accepted")
	}
	if _, err := c.save(screenSave{Config: screenConfig{Source: "mine", Screen: "clock"}, Delete: []string{"flowers"}}); err != nil {
		t.Fatal(err)
	}
	cfg, _, _ = c.load()
	if cfg.Screen != "clock" || cfg.Picture != nil || cfg.Clock.Face != "bold" {
		t.Fatalf("after delete screen.json = %+v", cfg)
	}
	if _, err := os.Stat(filepath.Join(c.dir, screenLibraryDir, "flowers.json")); !os.IsNotExist(err) {
		t.Fatal("deleted screen file remains")
	}
	if _, err := c.save(screenSave{Config: screenConfig{Source: "mine", Screen: "ghost"}}); err == nil {
		t.Fatal("unknown screen accepted")
	}
	// A damaged file is reported, the rest of the library still loads.
	os.WriteFile(filepath.Join(c.dir, screenLibraryDir, "bad.json"), []byte("{"), 0o644)
	state, _ = c.state()
	if list := state["screens"].([]screenSummary); len(list) != 1 || !strings.Contains(fmt.Sprint(state["load_error"]), "bad.json") {
		t.Fatalf("damaged library = %+v %v", list, state["load_error"])
	}
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func TestScreenImageImport(t *testing.T) {
	// A small picture keeps its dots and sits in the middle.
	small := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	small.Set(0, 0, color.White)
	small.Set(2, 1, color.NRGBA{R: 255, G: 255, B: 255, A: 0}) // see-through counts as dark
	var png1 bytes.Buffer
	if err := png.Encode(&png1, small); err != nil {
		t.Fatal(err)
	}
	anim, err := decodeScreenImage(png1.Bytes())
	if err != nil || len(anim.Frames) != 1 || anim.W != 25 || anim.H != 16 {
		t.Fatalf("small png = %+v, %v", anim, err)
	}
	px, _ := base64.StdEncoding.DecodeString(anim.Frames[0].PX)
	if px[7*25+11] != 255 || px[8*25+13] != 0 || bytes.Count(px, []byte{0}) != 399 {
		t.Fatalf("small png not centred: %v", px[7*25+10:7*25+15])
	}
	// A big picture is shrunk to fit whole: 100×32 → 25×8, centred vertically.
	big := image.NewGray(image.Rect(0, 0, 100, 32))
	for y := range 32 {
		for x := range 50 {
			big.SetGray(x, y, color.Gray{Y: 200})
		}
	}
	var png2 bytes.Buffer
	png.Encode(&png2, big)
	anim, _ = decodeScreenImage(png2.Bytes())
	px, _ = base64.StdEncoding.DecodeString(anim.Frames[0].PX)
	if px[4*25] < 190 || px[4*25+24] != 0 || px[3*25] != 0 || px[11*25] < 190 || px[12*25] != 0 {
		t.Fatalf("big png rows: %v / %v", px[3*25:3*25+3], px[4*25:4*25+3])
	}
	// A GIF keeps all its frames and their timing.
	anim, err = decodeScreenImage(screenTestGIF(t))
	if err != nil || len(anim.Frames) != 2 || anim.Frames[0].MS != 40 {
		t.Fatalf("gif = %+v, %v", anim, err)
	}
	if _, err := decodeScreenImage([]byte("not a picture")); err == nil {
		t.Fatal("garbage accepted")
	}
}
