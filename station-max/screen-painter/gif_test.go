package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image/color"
	"image/gif"
	"strings"
	"testing"
	"time"
)

func gifRules(t *testing.T, raw string) rules {
	t.Helper()
	r, warn, err := parseRules([]byte(raw))
	if err != nil || len(warn) > 0 {
		t.Fatalf("rules: %v %v", warn, err)
	}
	return r
}

func gifTotal(steps []gifStep) (n int) {
	for _, s := range steps {
		n += s.delay
	}
	return n
}

func distinct(steps []gifStep) int {
	seen := map[Frame]bool{}
	for _, s := range steps {
		seen[s.frame] = true
	}
	return len(seen)
}

func TestGIFBlinkingColon(t *testing.T) {
	r := gifRules(t, `{"version":1,"source":"mine","clock":{"face":"classic","colon":"blink","seconds":"none"}}`)
	steps, err := gifSteps(r, at(12, 34, 10, 250), at(12, 35, 5, 0))
	if err != nil {
		t.Fatal(err)
	}
	// 250 мс до первой половины секунды, потом 109 половинок по 500 мс.
	if len(steps) != 110 || gifTotal(steps) != 5475 || steps[0].delay != 25 {
		t.Fatalf("%d frames, %d cs, first %d", len(steps), gifTotal(steps), steps[0].delay)
	}
	for i, s := range steps[1:] {
		if s.delay != 50 {
			t.Fatalf("frame %d: %d cs", i+1, s.delay)
		}
		if s.frame == steps[i].frame {
			t.Fatalf("frame %d repeats the previous one", i+1)
		}
	}
	// Двоеточие горит и гаснет: два вида кадров в минуте, ещё два — с новыми цифрами.
	if distinct(steps) != 4 || steps[0].frame != Render(r.Clock, at(12, 34, 10, 0)) || steps[len(steps)-1].frame != Render(r.Clock, at(12, 35, 4, 600)) {
		t.Fatalf("%d kinds of frames, want 4", distinct(steps))
	}
}

func TestGIFSecondsBar(t *testing.T) {
	r := gifRules(t, `{"version":1,"source":"mine","clock":{"face":"classic","colon":"steady","seconds":"bar"}}`)
	steps, err := gifSteps(r, at(12, 34, 10, 0), at(12, 34, 20, 0))
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 10 || gifTotal(steps) != 1000 {
		t.Fatalf("%d frames, %d cs", len(steps), gifTotal(steps))
	}
	for i, s := range steps {
		if s.delay != 100 || s.frame != Render(r.Clock, at(12, 34, 10+i, 0)) {
			t.Fatalf("frame %d: %d cs or wrong second", i, s.delay)
		}
	}
}

func TestGIFPictureFromStart(t *testing.T) {
	pic := `{"frames":[`
	for i, ms := range []int{250, 250, 500} {
		px := make([]byte, screenW*screenH)
		px[i] = 255
		if i > 0 {
			pic += ","
		}
		pic += fmt.Sprintf(`{"ms":%d,"px":%q}`, ms, base64.StdEncoding.EncodeToString(px))
	}
	pic += `]}`
	r := gifRules(t, `{"version":1,"source":"mine","level":50,"clock":{"hide":true},"picture":`+pic+`}`)
	// Фаза картинки — от -at, какое бы время ни было.
	steps, err := gifSteps(r, at(7, 1, 3, 777), at(7, 1, 6, 777))
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 9 || gifTotal(steps) != 300 {
		t.Fatalf("%d frames, %d cs", len(steps), gifTotal(steps))
	}
	for i, s := range steps {
		want := []int{25, 25, 50}[i%3]
		if s.delay != want || s.frame[0][i%3] != 128 { // яркость 50% уже в кадре
			t.Fatalf("frame %d: %d cs, px %v", i, s.delay, s.frame[0][:3])
		}
	}
	// С часами: на секунде 12:34:59.9 → минута меняется посреди кадра картинки.
	r.Clock.Hide = false
	steps, _ = gifSteps(r, at(12, 34, 59, 900), at(12, 35, 1, 0))
	if gifTotal(steps) != 110 || steps[0].delay != 10 || distinct(steps) != len(steps) {
		t.Fatalf("with clock: %+v", delays(steps))
	}
}

func delays(steps []gifStep) []int {
	var d []int
	for _, s := range steps {
		d = append(d, s.delay)
	}
	return d
}

func TestGIFRoundingNoDrift(t *testing.T) {
	r := gifRules(t, `{"version":1,"source":"mine","clock":{"colon":"blink"},"picture":`+pictureJSON(33, [3]int{0, 0, 9}, [3]int{1, 0, 9}, [3]int{2, 0, 9})+`}`)
	from := at(12, 34, 10, 123)
	until := from.Add(65*time.Second + 4*time.Millisecond)
	steps, err := gifSteps(r, from, until)
	if err != nil {
		t.Fatal(err)
	}
	if gifTotal(steps) != 6500 {
		t.Fatalf("total %d cs, want 6500", gifTotal(steps))
	}
	for i, s := range steps {
		if s.delay < gifMinDelay {
			t.Fatalf("frame %d: %d cs", i, s.delay)
		}
	}
	// Один и тот же кадр весь отрезок — один кадр GIF.
	still := gifRules(t, `{"version":1,"source":"mine","clock":{"hide":true},"picture":`+pictureJSON(100, [3]int{0, 0, 9})+`}`)
	if steps, _ := gifSteps(still, from, until); len(steps) != 1 || steps[0].delay != 6500 {
		t.Fatalf("still: %v", delays(steps))
	}
	if _, err := gifSteps(still, until, from); err == nil {
		t.Fatal("until before at must fail")
	}
}

func TestGIFFile(t *testing.T) {
	r := gifRules(t, `{"version":1,"source":"mine","level":100,"clock":{"face":"classic","colon":"blink"}}`)
	steps, _ := gifSteps(r, at(12, 34, 10, 0), at(12, 35, 5, 0))
	b, err := encodeGIF(steps, 0)
	if err != nil {
		t.Fatal(err)
	}
	g, err := gif.DecodeAll(bytes.NewReader(b))
	if err != nil || g.LoopCount != 0 || len(g.Image) != len(steps) || g.Config.Width != screenW || g.Config.Height != screenH {
		t.Fatalf("gif: %v loop %d, %d frames", err, g.LoopCount, len(g.Image))
	}
	img := g.Image[0]
	for y := 0; y < screenH; y++ {
		for x := 0; x < screenW; x++ {
			if c := color.GrayModel.Convert(img.At(x, y)).(color.Gray); c.Y != steps[0].frame[y][x] {
				t.Fatalf("pixel %d,%d: %d want %d", x, y, c.Y, steps[0].frame[y][x])
			}
		}
	}
	b, _ = blankGIF()
	g, err = gif.DecodeAll(bytes.NewReader(b))
	if err != nil || len(g.Image) != 1 || g.Delay[0] != 10 || g.LoopCount != -1 || strings.Trim(string(g.Image[0].Pix), "\x00") != "" {
		t.Fatalf("blank: %v %+v", err, g)
	}
}

func TestGIFFast(t *testing.T) {
	// Худший случай: 400 кадров по 20 мс и секунды — отрезок 65 с.
	pic := `{"frames":[`
	for i := 0; i < 400; i++ {
		px := make([]byte, screenW*screenH)
		px[i] = 200
		if i > 0 {
			pic += ","
		}
		pic += fmt.Sprintf(`{"ms":20,"px":%q}`, base64.StdEncoding.EncodeToString(px))
	}
	r := gifRules(t, `{"version":1,"source":"mine","clock":{"seconds":"bar"},"picture":`+pic+`]}}`)
	start := time.Now()
	steps, err := gifSteps(r, at(12, 34, 0, 0), at(12, 35, 5, 0))
	if err != nil {
		t.Fatal(err)
	}
	b, err := encodeGIF(steps, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d frames, %d KB, %v", len(steps), len(b)/1024, time.Since(start))
}
