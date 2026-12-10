package main

import (
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func at(h, m, s, ms int) time.Time { return time.Date(2026, 12, 10, h, m, s, ms*1e6, time.UTC) }

func clockOf(face string) Clock {
	c := defaultClock()
	c.Face = face
	return c
}

func lit(f Frame) int {
	n := 0
	for y := range f {
		for _, v := range f[y] {
			if v > 0 {
				n++
			}
		}
	}
	return n
}

// diff — сколько пикселей заметно различаются (больше чем на полтона).
func diff(a, b Frame) int {
	n := 0
	for y := range a {
		for x := range a[y] {
			d := int(a[y][x]) - int(b[y][x])
			if d > 64 || d < -64 {
				n++
			}
		}
	}
	return n
}

func TestEveryFaceRendersWithinBounds(t *testing.T) {
	for _, face := range faceNames {
		for _, sec := range secondsNames {
			for _, h24 := range []bool{true, false} {
				for _, align := range alignNames {
					for _, tm := range []time.Time{at(12, 34, 0, 0), at(9, 5, 59, 900), at(23, 59, 30, 0), at(0, 0, 0, 0)} {
						clk := Clock{Face: face, Hour24: h24, Colon: colonSteady, Seconds: sec, Align: align}
						c := renderCanvas(clk, tm)
						if c.clipped != 0 {
							t.Fatalf("%+v at %s: %d pixels outside the screen", clk, tm.Format("15:04:05"), c.clipped)
						}
						if lit(c.f) < 10 {
							t.Fatalf("%+v at %s: almost empty frame", clk, tm.Format("15:04"))
						}
					}
				}
			}
		}
	}
}

// Пока секунды на нуле, полоска пуста: значит, цифры не заходят на строки 14–15.
func TestDigitsLeaveSecondsRowFree(t *testing.T) {
	for _, face := range faceNames {
		for _, sec := range []string{secBar} {
			clk := clockOf(face)
			clk.Seconds, clk.Colon = sec, colonSteady
			f := Render(clk, at(12, 34, 0, 0))
			for _, y := range []int{screenH - 2, screenH - 1} {
				for x, v := range f[y] {
					if v != 0 {
						t.Fatalf("%s: pixel (%d,%d)=%d in the seconds rows", face, x, y, v)
					}
				}
			}
		}
	}
}

func TestDigitsAreDistinguishable(t *testing.T) {
	for _, face := range faceNames {
		clk := clockOf(face)
		clk.Colon = colonSteady
		var frames [10]Frame
		for d := 0; d < 10; d++ {
			frames[d] = Render(clk, at(10+d%10, 50+d, 0, 0)) // меняются единицы минут и часов
		}
		need := 2
		if face == faceBar {
			need = 1 // в полосах цифр нет: разные минуты — разные полосы
		}
		for a := 0; a < 10; a++ {
			for b := a + 1; b < 10; b++ {
				if n := diff(frames[a], frames[b]); n < need {
					t.Errorf("%s: times %d and %d differ in %d pixels", face, a, b, n)
				}
			}
		}
	}
	// Шрифты отдельно: все десять цифр каждого шрифта попарно разные хотя бы в 2 пикселях.
	for name, f := range glyphFonts {
		for a := 0; a < 10; a++ {
			if len(f.digits[a]) != f.h {
				t.Fatalf("%s digit %d: height %d, want %d", name, a, len(f.digits[a]), f.h)
			}
			for b := a + 1; b < 10; b++ {
				n := 0
				for y := range f.digits[a] {
					for x := range f.digits[a][y] {
						if (f.digits[a][y][x] > 64) != (f.digits[b][y][x] > 64) {
							n++
						}
					}
				}
				if n < 2 {
					t.Errorf("%s: digits %d and %d differ in %d pixels", name, a, b, n)
				}
			}
		}
	}
}

func TestBinaryEncodesBCD(t *testing.T) {
	f := Render(clockOf(faceBinary), at(12, 34, 0, 0))
	// столбики: x=1 (десятки часов), 6, 15, 20; разряды снизу вверх с шагом 4 строки, низ — строка 12
	cols := []struct{ x, v, bits int }{{1, 1, 2}, {6, 2, 4}, {15, 3, 3}, {20, 4, 4}}
	for _, c := range cols {
		for b := 0; b < c.bits; b++ {
			on := f[12-4*b][c.x] == lvFull
			if on != (c.v>>b&1 == 1) {
				t.Fatalf("column x=%d bit %d: on=%v, want value %d", c.x, b, on, c.v)
			}
		}
	}
}

func TestColonStates(t *testing.T) {
	for _, face := range []string{faceClassic, faceBold, faceTall, faceDots, faceBinary} {
		clk := clockOf(face)
		clk.Colon = colonSteady
		steady0, steady5 := Render(clk, at(12, 34, 7, 0)), Render(clk, at(12, 34, 7, 600))
		if steady0 != steady5 {
			t.Errorf("%s: steady colon changed within a second", face)
		}
		clk.Colon = colonBlink
		on, off := Render(clk, at(12, 34, 7, 100)), Render(clk, at(12, 34, 7, 600))
		if on != steady0 {
			t.Errorf("%s: blink colon in the first half of a second must match steady", face)
		}
		if n := diff(on, off); n < 2 {
			t.Errorf("%s: blink colon on/off differ in %d pixels", face, n)
		}
		clk.Colon = colonOff
		if f := Render(clk, at(12, 34, 7, 100)); f != off {
			t.Errorf("%s: colon off must look like blink in its dark half", face)
		}
	}
}

func TestHour12AndAlign(t *testing.T) {
	clk := clockOf(faceClassic)
	clk.Colon = colonSteady
	clk.Hour24 = false
	if Render(clk, at(21, 5, 0, 0)) != Render(clk, at(9, 5, 0, 0)) {
		t.Fatal("12-hour mode: 21:05 must look like 9:05")
	}
	if Render(clk, at(0, 5, 0, 0)) != Render(clk, at(12, 5, 0, 0)) {
		t.Fatal("12-hour mode: 00:05 must show 12:05")
	}
	first := func(f Frame) int {
		for x := 0; x < screenW; x++ {
			for y := 0; y < screenH; y++ {
				if f[y][x] > 0 {
					return x
				}
			}
		}
		return -1
	}
	center := first(Render(clk, at(9, 5, 0, 0)))
	clk.Align = alignLeft
	if left := first(Render(clk, at(9, 5, 0, 0))); left != 0 || center <= 0 {
		t.Fatalf("9:05: left-aligned starts at %d, centred at %d", left, center)
	}
}

func TestSecondsBarAndDot(t *testing.T) {
	clk := clockOf(faceClassic)
	clk.Seconds = secBar
	row := func(f Frame) (n int) {
		for _, v := range f[screenH-1] {
			if v > 0 {
				n++
			}
		}
		return
	}
	if a, b := row(Render(clk, at(12, 34, 10, 0))), row(Render(clk, at(12, 34, 50, 0))); a >= b || b == 0 {
		t.Fatalf("seconds bar must grow: %d at :10, %d at :50", a, b)
	}
	if Render(clk, at(12, 34, 30, 0)) == Render(clk, at(12, 34, 30, 200)) {
		// 25 px за 60 с: за 0,2 с край полосы меняет оттенок
		t.Fatal("seconds bar does not animate within a second")
	}
	clk.Seconds = secDot
	if n := row(Render(clk, at(12, 34, 30, 0))); n < 1 || n > 2 {
		t.Fatalf("seconds dot: %d pixels lit", n)
	}
}

func TestRulesDefaultsAndValidation(t *testing.T) {
	r, warn, err := loadRules(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil || len(warn) > 0 || r != defaultRules() || r.Source != srcYandex {
		t.Fatalf("missing file: %+v %v %v", r, warn, err)
	}
	r, warn, err = parseRules([]byte(`{"version":1,"source":"mine","level":40,"clock":{"face":"bold","hour24":false,"colon":"off","seconds":"dot","align":"left"}}`))
	want := rules{Source: srcMine, Level: 40, Clock: Clock{Face: faceBold, Colon: colonOff, Seconds: secDot, Align: alignLeft}}
	if err != nil || len(warn) > 0 || r != want {
		t.Fatalf("full rules: %+v %v %v", r, warn, err)
	}
	r, warn, err = parseRules([]byte(`{"version":1,"source":"mine"}`))
	if err != nil || len(warn) > 0 || r.Level != 100 || r.Clock != defaultClock() {
		t.Fatalf("defaults: %+v %v %v", r, warn, err)
	}
	r, warn, err = parseRules([]byte(`{"version":1,"source":"mine","level":250,"clock":{"face":"comic","colon":"wink"}}`))
	if err != nil || len(warn) != 3 || r.Level != 100 || r.Clock.Face != faceClassic || r.Clock.Colon != colonBlink || r.Source != srcMine {
		t.Fatalf("soft errors: %+v %v %v", r, warn, err)
	}
	for _, bad := range []string{`{"version":2,"source":"mine"}`, `{"source":"mine"}`, `{"version":1,`} {
		if _, _, err := parseRules([]byte(bad)); err == nil {
			t.Fatalf("%s: want an error", bad)
		}
	}
}

func TestRenderJSON(t *testing.T) {
	clk := Clock{Face: faceDots, Hour24: true, Colon: colonBlink, Seconds: secNone, Align: alignCenter}
	tm, _ := time.Parse(time.RFC3339, "2026-12-10T12:34:56+03:00")
	raw, err := renderJSON(clk, tm, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		W, H   int
		Frames []struct {
			MS int
			Px string
		}
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.W != 25 || out.H != 16 || len(out.Frames) != 2 {
		t.Fatalf("blink without seconds = 2 frames of 500 ms: %s", raw)
	}
	total := 0
	for _, f := range out.Frames {
		px, _ := base64.StdEncoding.DecodeString(f.Px)
		if len(px) != 400 {
			t.Fatalf("frame has %d bytes", len(px))
		}
		total += f.MS
	}
	if total != 1000 || out.Frames[0].MS != 500 {
		t.Fatalf("frame timing: %s", raw)
	}
	clk.Seconds = secBar
	raw, _ = renderJSON(clk, tm, 100)
	if strings.Count(string(raw), `"ms"`) < 5 {
		t.Fatalf("seconds bar must animate: %s", raw)
	}
	for _, bad := range []string{`{"face":"comic"}`, `{"face":"dots","colour":"red"}`, `nope`} {
		if _, err := parseClockStrict(bad); err == nil {
			t.Fatalf("%s: want an error", bad)
		}
	}
}

func TestScalePix(t *testing.T) {
	if scalePix(0, 100) != 0 || scalePix(255, 100) != 255 || scalePix(255, 50) != 128 || scalePix(8, 1) != 1 {
		t.Fatal("scalePix")
	}
}
