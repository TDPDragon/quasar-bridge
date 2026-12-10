package main

// GIF для экрана: Bridge отдаёт её колонке через draw_led_screen, и колонка рисует
// её сама. painter только собирает файл, в fb4 не пишет.
//
//	screen-painter -render-gif -rules screen.json -at T -until T -out file.gif
//	screen-painter -blank-gif -out file.gif
//
// Кадр = кадр картинки (фаза от -at, с кадра 0) + часы со сдвигом, яркость level уже
// применена. Время на часах — настоящее время кадра в зоне колонки (clockZone).
// Кадры меняются только на событиях: граница кадра картинки, каждые 500 мс по часам
// (мигание двоеточия; секунды и полоски меняются раз в секунду). Одинаковые соседние
// кадры склеены. Задержки кратны 10 мс и считаются от начала, поэтому не копят дрейф:
// их сумма равна until-at, округлённому до 10 мс.

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"os"
	"time"
)

const (
	gifTick     = 500 * time.Millisecond // шаг часов: мигание двоеточия
	gifMinDelay = 2                      // сотых секунды: короче кадр многие плееры растягивают до 100 мс
	gifMaxSpan  = 10 * time.Minute
)

var grayPalette = func() color.Palette {
	p := make(color.Palette, 256)
	for i := range p {
		p[i] = color.Gray{Y: uint8(i)}
	}
	return p
}()

// clockAt — часы в момент t с шагом 500 мс: секунды, полоски и цифры берутся на начало
// секунды, а погашенное двоеточие второй половины секунды — как colon off.
func clockAt(clk Clock, t time.Time) Frame {
	sec := t.Truncate(time.Second)
	if clk.Colon == colonBlink && t.Sub(sec) >= gifTick {
		clk.Colon = colonOff
	}
	return Render(clk, sec)
}

// gifFrame — кадр экрана: картинка (фаза от начала GIF) и часы поверх, с яркостью.
func gifFrame(r rules, pic *Frame, t time.Time) Frame {
	var c Frame
	if !r.Clock.Hide {
		c = clockAt(r.Clock, t)
	}
	out := layer(pic, r.Clock, c)
	for y := range out {
		for x, v := range out[y] {
			out[y][x] = scalePix(v, r.Level)
		}
	}
	return out
}

type gifStep struct {
	frame Frame
	delay int // сотые секунды
}

// gifSteps раскладывает отрезок [at, until) на кадры. Время кадров — at в зоне часов.
func gifSteps(r rules, at, until time.Time) ([]gifStep, error) {
	span := until.Sub(at)
	if span <= 0 {
		return nil, errors.New("-until должно быть позже -at")
	}
	if span > gifMaxSpan {
		return nil, fmt.Errorf("отрезок %v длиннее %v", span, gifMaxSpan)
	}
	pic := r.Picture
	if pic != nil && len(pic.frames) == 0 {
		pic = nil
	}
	cs := func(t time.Time) int { return int((t.Sub(at) + 5*time.Millisecond) / (10 * time.Millisecond)) }

	var steps []gifStep
	emitted := 0 // до какой сотой уже выданы кадры
	pi, picEnd := 0, at
	if pic != nil {
		picEnd = at.Add(time.Duration(pic.ms[0]) * time.Millisecond)
	}
	for t := at; t.Before(until); {
		next := until
		if !r.Clock.Hide {
			if tick := t.Truncate(gifTick).Add(gifTick); tick.Before(next) {
				next = tick
			}
		}
		var pf *Frame
		if pic != nil {
			pf = &pic.frames[pi]
			if picEnd.Before(next) {
				next = picEnd
			}
		}
		frame := gifFrame(r, pf, t)
		end := cs(next)
		switch {
		case len(steps) > 0 && steps[len(steps)-1].frame == frame:
			steps[len(steps)-1].delay += end - emitted
			emitted = end
		case end-emitted >= gifMinDelay:
			steps = append(steps, gifStep{frame, end - emitted})
			emitted = end
		}
		// Кадр короче 20 мс не выдаём: его время достаётся следующему (или предыдущему в конце).
		t = next
		if pic != nil && !picEnd.After(t) {
			pi = (pi + 1) % len(pic.frames)
			picEnd = picEnd.Add(time.Duration(pic.ms[pi]) * time.Millisecond)
		}
	}
	if total := cs(until); emitted < total {
		if len(steps) == 0 {
			steps = append(steps, gifStep{gifFrame(r, nil, at), 0})
		}
		steps[len(steps)-1].delay += total - emitted
	}
	return steps, nil
}

func encodeGIF(steps []gifStep, loop int) ([]byte, error) {
	g := &gif.GIF{LoopCount: loop}
	for _, s := range steps {
		img := image.NewPaletted(image.Rect(0, 0, screenW, screenH), grayPalette)
		for y := range s.frame {
			copy(img.Pix[y*img.Stride:], s.frame[y][:])
		}
		g.Image = append(g.Image, img)
		g.Delay = append(g.Delay, s.delay)
		g.Disposal = append(g.Disposal, gif.DisposalNone)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func renderGIFCLI(args []string) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(os.Stderr, format+"\n", a...)
		return 2
	}
	opts, err := cliOpts(args, "-rules", "-at", "-until", "-out")
	if err != nil {
		return fail("%v\nиспользование: -render-gif -rules screen.json -at RFC3339 -until RFC3339 -out file.gif", err)
	}
	raw, err := os.ReadFile(opts["-rules"])
	if err != nil {
		return fail("правила: %v", err)
	}
	r, warn, err := parseRules(raw)
	if err != nil {
		return fail("правила: %v", err)
	}
	for _, w := range warn {
		fmt.Fprintf(os.Stderr, "предупреждение: %s\n", w)
	}
	var at, until time.Time
	if at, err = time.Parse(time.RFC3339Nano, opts["-at"]); err != nil {
		return fail("-at: %v", err)
	}
	if until, err = time.Parse(time.RFC3339Nano, opts["-until"]); err != nil {
		return fail("-until: %v", err)
	}
	steps, err := gifSteps(r, at.In(clockZone()), until.In(clockZone()))
	if err != nil {
		return fail("%v", err)
	}
	b, err := encodeGIF(steps, 0)
	if err != nil {
		return fail("gif: %v", err)
	}
	if err := os.WriteFile(opts["-out"], b, 0o644); err != nil {
		return fail("%v", err)
	}
	return 0
}

// blankGIF — один чёрный кадр 100 мс без повтора: так Bridge отдаёт экран Яндексу.
func blankGIF() ([]byte, error) { return encodeGIF([]gifStep{{delay: 10}}, -1) }

func blankGIFCLI(args []string) int {
	opts, err := cliOpts(args, "-out")
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\nиспользование: -blank-gif -out file.gif\n", err)
		return 2
	}
	b, err := blankGIF()
	if err == nil {
		err = os.WriteFile(opts["-out"], b, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return 0
}

// cliOpts — пары «-ключ значение»; все перечисленные ключи обязательны, других нет.
func cliOpts(args []string, keys ...string) (map[string]string, error) {
	opts := map[string]string{}
	for _, k := range keys {
		opts[k] = ""
	}
	for i := 0; i < len(args); i += 2 {
		v, ok := opts[args[i]]
		if !ok {
			return nil, fmt.Errorf("неизвестный параметр %s", args[i])
		}
		if i+1 >= len(args) {
			return nil, fmt.Errorf("у %s нет значения", args[i])
		}
		if v != "" {
			return nil, fmt.Errorf("%s указан дважды", args[i])
		}
		opts[args[i]] = args[i+1]
	}
	for _, k := range keys {
		if opts[k] == "" {
			return nil, fmt.Errorf("нужен %s", k)
		}
	}
	return opts, nil
}
