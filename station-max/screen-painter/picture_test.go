package main

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

// pictureJSON — картинка из кадров, где в каждом кадре горит одна точка (x,y) яркостью v.
func pictureJSON(ms int, dots ...[3]int) string {
	var frames []string
	for _, d := range dots {
		px := make([]byte, screenW*screenH)
		px[d[1]*screenW+d[0]] = byte(d[2])
		frames = append(frames, fmt.Sprintf(`{"ms":%d,"px":%q}`, ms, base64.StdEncoding.EncodeToString(px)))
	}
	return `{"frames":[` + strings.Join(frames, ",") + `]}`
}

func TestRulesWithPicture(t *testing.T) {
	r, warn, err := parseRules([]byte(`{"version":1,"source":"mine","screen":"flowers","clock":{"hide":true,"dx":-3,"dy":40},"picture":` + pictureJSON(250, [3]int{1, 2, 200}, [3]int{3, 4, 90}) + `}`))
	if err != nil || len(warn) != 1 || !strings.Contains(warn[0], "dy") {
		t.Fatalf("rules: %v %v", warn, err)
	}
	if r.Screen != "flowers" || !r.Clock.Hide || r.Clock.DX != -3 || r.Clock.DY != screenH-1 {
		t.Fatalf("clock: %+v", r.Clock)
	}
	if r.Picture == nil || len(r.Picture.frames) != 2 || r.Picture.total != 500 || r.Picture.frames[0][2][1] != 200 || r.Picture.frames[1][4][3] != 90 {
		t.Fatalf("picture: %+v", r.Picture)
	}
	// Битая картинка: правила применяются, экран без картинки, с предупреждением.
	r, warn, err = parseRules([]byte(`{"version":1,"source":"mine","picture":{"frames":[{"ms":100,"px":"AAAA"}]}}`))
	if err != nil || r.Picture != nil || len(warn) != 1 || r.Source != srcMine {
		t.Fatalf("broken picture: %+v %v %v", r, warn, err)
	}
	// Пустая картинка — то же, что её нет.
	if r, warn, err = parseRules([]byte(`{"version":1,"source":"mine","picture":{"frames":[]}}`)); err != nil || r.Picture != nil || len(warn) > 0 {
		t.Fatalf("empty picture: %+v %v %v", r, warn, err)
	}
}

func TestLayerAndShift(t *testing.T) {
	clk := clockOf(faceClassic)
	clk.Colon = colonSteady
	now := at(12, 34, 0, 0)
	plain := Render(clk, now)
	if got := layer(nil, clk, Render(clk, now)); got != plain {
		t.Fatal("without picture and shift layer must equal Render")
	}
	// Сдвиг: каждая точка часов переезжает на (dx,dy).
	clk.DX, clk.DY = 2, -3
	moved := layer(nil, clk, Render(clk, now))
	for y := 0; y < screenH; y++ {
		for x := 0; x < screenW; x++ {
			var want uint8
			if sy, sx := y+3, x-2; sy >= 0 && sy < screenH && sx >= 0 && sx < screenW {
				want = plain[sy][sx]
			}
			if moved[y][x] != want {
				t.Fatalf("shifted clock at %d,%d = %d, want %d", x, y, moved[y][x], want)
			}
		}
	}
	// Картинка под часами: горит то, что ярче.
	r, _, _ := parseRules([]byte(`{"version":1,"picture":` + pictureJSON(100, [3]int{0, 15, 77}) + `}`))
	clk.DX, clk.DY = 0, 0
	withPic := layer(&r.Picture.frames[0], clk, Render(clk, now))
	if withPic[15][0] != 77 {
		t.Fatalf("picture pixel = %d", withPic[15][0])
	}
	for y := range plain {
		for x := range plain[y] {
			if withPic[y][x] < plain[y][x] {
				t.Fatalf("picture dimmed the clock at %d,%d", x, y)
			}
		}
	}
	clk.Hide = true
	if got := layer(&r.Picture.frames[0], clk, Render(clk, now)); lit(got) != 1 || got[15][0] != 77 {
		t.Fatalf("hidden clock: %d lit", lit(got))
	}
}
