package main

// Циферблаты экрана 25x16. Экран белый монохромный, яркость пикселя 0..255 (R=G=B),
// оттенки серого он показывает плавно: ими сглаживаем углы и приглушаем второстепенное.
//
// Все шрифты нарисованы под этот экран вручную. Символы в рисунках:
//
//	'#' полная яркость, '+' сглаживание, 'o' связка точек, '-' слабая связка, ',' фон матрицы, '.' пусто.

import (
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	screenW = 25
	screenH = 16
)

// Frame — кадр экрана: яркость каждого пикселя 0..255, строки сверху вниз.
type Frame [screenH][screenW]uint8

const (
	faceClassic = "classic"
	faceBold    = "bold"
	faceTall    = "tall"
	faceDots    = "dots"
	faceBinary  = "binary"
	faceBar     = "bar"

	colonBlink  = "blink"
	colonSteady = "steady"
	colonOff    = "off"

	secNone = "none"
	secBar  = "bar"
	secDot  = "dot"

	alignCenter = "center"
	alignLeft   = "left"
)

var (
	faceNames    = []string{faceClassic, faceBold, faceTall, faceDots, faceBinary, faceBar}
	colonNames   = []string{colonBlink, colonSteady, colonOff}
	secondsNames = []string{secNone, secBar, secDot}
	alignNames   = []string{alignCenter, alignLeft}
)

// Clock — как рисовать часы.
type Clock struct {
	Face    string
	Hour24  bool
	Colon   string
	Seconds string
	Align   string
	Size    string // s | m | l, пусто — родной размер шрифта (sizes.go)
	Hide    bool   // не рисовать часы (свой экран без времени)
	DX, DY  int    // сдвиг часов в точках, рисует layer (picture.go)
}

func defaultClock() Clock {
	return Clock{Face: faceClassic, Hour24: true, Colon: colonBlink, Seconds: secNone, Align: alignCenter}
}

const (
	lvFull  = 255
	lvAA    = 110 // сглаживание углов
	lvLink  = 72  // связка соседних точек в «dots»
	lvLinkD = 40  // диагональная связка
	lvGrid  = 8   // невключённые точки матрицы в «dots»
	lvOffB  = 26  // погашенный разряд в «binary»
	lvTrack = 18  // пустая часть полос в «bar»
	lvTick  = 90  // риски шкалы
	lvSec   = 170 // секундная полоска: второстепенная, чуть тусклее цифр
)

var pixLevel = map[byte]uint8{'#': lvFull, '+': lvAA, 'o': lvLink, '-': lvLinkD, ',': lvGrid, '.': 0, ' ': 0}

type glyph [][]uint8

func parseGlyph(w int, rows ...string) glyph {
	g := make(glyph, len(rows))
	for y, r := range rows {
		if len(r) != w {
			panic(fmt.Sprintf("glyph row %q: want width %d", r, w))
		}
		g[y] = make([]uint8, w)
		for x := 0; x < w; x++ {
			v, ok := pixLevel[r[x]]
			if !ok {
				panic(fmt.Sprintf("glyph row %q: unknown pixel %q", r, r[x]))
			}
			g[y][x] = v
		}
	}
	return g
}

// font — цифровой шрифт и раскладка ЧЧ:ММ.
type font struct {
	w, h     int
	gapDigit int // между цифрами часов (и минут)
	gapColon int // по обе стороны двоеточия
	digits   [10]glyph
	colonOn  glyph // ширина двоеточия = ширина этого рисунка
	colonOff glyph // что видно, когда двоеточие погашено (nil — ничего)
}

func (f *font) colonW() int { return len(f.colonOn[0]) }

// classic: 5x7, как на знакосинтезирующих дисплеях. Ровно 25 px в ширину.
var fontClassic = &font{
	w: 5, h: 7, gapDigit: 1, gapColon: 1,
	digits: [10]glyph{
		parseGlyph(5, ".###.", "#...#", "#...#", "#...#", "#...#", "#...#", ".###."),
		parseGlyph(5, "..#..", ".##..", "..#..", "..#..", "..#..", "..#..", ".###."),
		parseGlyph(5, ".###.", "#...#", "....#", "...#.", "..#..", ".#...", "#####"),
		parseGlyph(5, ".###.", "#...#", "....#", "..##.", "....#", "#...#", ".###."),
		parseGlyph(5, "...#.", "..##.", ".#.#.", "#..#.", "#####", "...#.", "...#."),
		parseGlyph(5, "#####", "#....", "####.", "....#", "....#", "#...#", ".###."),
		parseGlyph(5, "..##.", ".#...", "#....", "####.", "#...#", "#...#", ".###."),
		parseGlyph(5, "#####", "....#", "...#.", "..#..", ".#...", ".#...", ".#..."),
		parseGlyph(5, ".###.", "#...#", "#...#", ".###.", "#...#", "#...#", ".###."),
		parseGlyph(5, ".###.", "#...#", "#...#", ".####", "....#", "...#.", ".##.."),
	},
	colonOn: parseGlyph(1, ".", ".", "#", ".", "#", ".", "."),
}

// bold: 5x12, штрихи по 2 px, скруглённые углы. Почти во всю высоту экрана.
var fontBold = &font{
	w: 5, h: 12, gapDigit: 1, gapColon: 1,
	digits: [10]glyph{
		parseGlyph(5, "+###+", "#####", "##.##", "##.##", "##.##", "##.##", "##.##", "##.##", "##.##", "##.##", "#####", "+###+"),
		parseGlyph(5, "..##.", ".###.", "####.", "+.##.", "..##.", "..##.", "..##.", "..##.", "..##.", "..##.", "#####", "#####"),
		parseGlyph(5, "+###+", "#####", "##.##", "...##", "..+##", ".+##+", "+##+.", "##+..", "##...", "##...", "#####", "#####"),
		parseGlyph(5, "+###+", "#####", "##.##", "...##", "...##", ".###+", ".####", "...##", "...##", "##.##", "#####", "+###+"),
		parseGlyph(5, "##.##", "##.##", "##.##", "##.##", "##.##", "#####", "#####", "...##", "...##", "...##", "...##", "...##"),
		parseGlyph(5, "#####", "#####", "##...", "##...", "##...", "####+", "#####", "...##", "...##", "##.##", "#####", "+###+"),
		parseGlyph(5, "+###+", "#####", "##.#+", "##...", "##...", "####+", "#####", "##.##", "##.##", "##.##", "#####", "+###+"),
		parseGlyph(5, "#####", "#####", "...##", "...##", "..+##", "..##+", "..##.", ".+##.", ".##+.", ".##..", ".##..", ".##.."),
		parseGlyph(5, "+###+", "#####", "##.##", "##.##", "##.##", "+###+", "+###+", "##.##", "##.##", "##.##", "#####", "+###+"),
		parseGlyph(5, "+###+", "#####", "##.##", "##.##", "##.##", "#####", "+####", "...##", "...##", "+#.##", "#####", "+###+"),
	},
	colonOn: parseGlyph(1, ".", ".", ".", "#", "#", ".", ".", "#", "#", ".", ".", "."),
}

// tall: узкие высокие 3x13, штрих 1 px, скругления серым.
var fontTall = &font{
	w: 3, h: 13, gapDigit: 2, gapColon: 2,
	digits: [10]glyph{
		tallGlyph("+#+", "#.#", "#.#", "#.#", "#.#", "#.#", "#.#", "#.#", "#.#", "#.#", "#.#", "#.#", "+#+"),
		tallGlyph("+#.", "##.", ".#.", ".#.", ".#.", ".#.", ".#.", ".#.", ".#.", ".#.", ".#.", ".#.", "###"),
		tallGlyph("+#+", "#.#", "..#", "..#", "..#", "..#", "+#+", "#..", "#..", "#..", "#..", "#..", "###"),
		tallGlyph("+#+", "#.#", "..#", "..#", "..#", "..#", ".##", "..#", "..#", "..#", "..#", "#.#", "+#+"),
		tallGlyph("#.#", "#.#", "#.#", "#.#", "#.#", "#.#", "###", "..#", "..#", "..#", "..#", "..#", "..#"),
		tallGlyph("###", "#..", "#..", "#..", "#..", "#..", "##+", "..#", "..#", "..#", "..#", "#.#", "+#+"),
		tallGlyph("+##", "#..", "#..", "#..", "#..", "#..", "##+", "#.#", "#.#", "#.#", "#.#", "#.#", "+#+"),
		tallGlyph("###", "..#", "..#", "..#", "..#", ".+#", ".#+", ".#.", ".#.", ".#.", ".#.", ".#.", ".#."),
		tallGlyph("+#+", "#.#", "#.#", "#.#", "#.#", "#.#", "-#-", "#.#", "#.#", "#.#", "#.#", "#.#", "+#+"),
		tallGlyph("+#+", "#.#", "#.#", "#.#", "#.#", "#.#", "+##", "..#", "..#", "..#", "..#", "..#", "##+"),
	},
	colonOn: parseGlyph(1, ".", ".", ".", ".", "#", ".", ".", ".", "#", ".", ".", ".", "."),
}

func tallGlyph(rows ...string) glyph { return parseGlyph(3, rows...) }

// dots: точечная матрица 3x5 с шагом 2 px. Включённые точки соединены тусклыми связками,
// невключённые еле видны — получается «табло». Все точки экрана лежат на одной сетке.
var fontDots = &font{
	w: 5, h: 9, gapDigit: 1, gapColon: 1,
	digits: [10]glyph{
		dotGlyph(".#.", "#.#", "#.#", "#.#", ".#."),
		dotGlyph(".#.", "##.", ".#.", ".#.", "###"),
		dotGlyph(".#.", "#.#", "..#", ".#.", "###"),
		dotGlyph("##.", "..#", ".#.", "..#", "##."),
		dotGlyph("#.#", "#.#", "###", "..#", "..#"),
		dotGlyph("###", "#..", "##.", "..#", "##."),
		dotGlyph(".##", "#..", "##.", "#.#", ".#."),
		dotGlyph("###", "..#", ".#.", ".#.", ".#."),
		dotGlyph(".#.", "#.#", ".#.", "#.#", ".#."),
		dotGlyph(".#.", "#.#", ".##", "..#", "##."),
	},
	colonOn:  dotGlyph(".", "#", ".", "#", "."),
	colonOff: dotGlyph(".", ".", ".", ".", "."),
}

// dotGlyph раскладывает матрицу точек на пиксели с шагом 2.
func dotGlyph(rows ...string) glyph {
	cols := len(rows[0])
	on := func(c, r int) bool { return r >= 0 && r < len(rows) && c >= 0 && c < cols && rows[r][c] == '#' }
	w, h := cols*2-1, len(rows)*2-1
	g := make(glyph, h)
	for y := range g {
		g[y] = make([]uint8, w)
	}
	for r := range rows {
		for c := 0; c < cols; c++ {
			x, y := c*2, r*2
			if on(c, r) {
				g[y][x] = lvFull
			} else {
				g[y][x] = lvGrid
			}
			if on(c, r) && on(c+1, r) {
				g[y][x+1] = lvLink
			}
			if on(c, r) && on(c, r+1) {
				g[y+1][x] = lvLink
			}
			if (on(c, r) && on(c+1, r+1)) || (on(c+1, r) && on(c, r+1)) {
				// диагональ рисуем, только если её не замыкают прямые связки (иначе получается клякса)
				if !(on(c+1, r) && on(c, r+1) && on(c, r) && on(c+1, r+1)) {
					g[y+1][x+1] = lvLinkD
				}
			}
		}
	}
	return g
}

var glyphFonts = map[string]*font{faceClassic: fontClassic, faceBold: fontBold, faceTall: fontTall, faceDots: fontDots}

// ---------- холст ----------

type canvas struct {
	f       Frame
	clipped int // сколько пикселей пытались нарисовать за краем (для тестов)
}

func (c *canvas) set(x, y int, v uint8) {
	if v == 0 {
		return
	}
	if x < 0 || x >= screenW || y < 0 || y >= screenH {
		c.clipped++
		return
	}
	if v > c.f[y][x] {
		c.f[y][x] = v
	}
}

func (c *canvas) draw(g glyph, x0, y0 int) {
	for y, row := range g {
		for x, v := range row {
			c.set(x0+x, y0+y, v)
		}
	}
}

func level(k float64, v float64) uint8 {
	k = math.Max(0, math.Min(1, k))
	return uint8(k*v + 0.5)
}

// ---------- отрисовка ----------

// Render рисует часы на момент t (время показывается в зоне t). Чистая функция.
func Render(clk Clock, t time.Time) Frame { return renderCanvas(clk, t).f }

func renderCanvas(clk Clock, t time.Time) *canvas {
	c := &canvas{}
	hh, mm, ss := t.Clock()
	sub := float64(t.Nanosecond()) / 1e9
	colon := clk.Colon == colonSteady || (clk.Colon == colonBlink && sub < 0.5)
	area := screenH // строки под цифры
	if clk.Seconds == secBar || clk.Seconds == secDot {
		area = screenH - 2 // строка 15 — секунды, 14 — зазор
	}
	dispH := hh
	if !clk.Hour24 {
		if dispH = hh % 12; dispH == 0 {
			dispH = 12
		}
	}
	switch clk.Face {
	case faceBinary:
		drawBinary(c, clk, dispH, mm, colon, area)
	case faceBar:
		drawBars(c, clk, hh, mm, float64(ss)+sub)
	default:
		f := fontFor(clk.Face, clk.Size)
		drawDigits(c, f, clk, dispH, mm, colon, area)
	}
	sec := (float64(ss) + sub) / 60
	switch clk.Seconds {
	case secBar:
		for x := 0; x < screenW; x++ {
			c.set(x, screenH-1, level(sec*screenW-float64(x), lvSec))
		}
	case secDot:
		p := sec * (screenW - 1)
		i := int(p)
		fr := p - float64(i)
		c.set(i, screenH-1, level(1-fr, lvFull))
		if i+1 < screenW {
			c.set(i+1, screenH-1, level(fr, lvFull))
		}
	}
	return c
}

func alignX(clk Clock, w int) int {
	if clk.Align == alignLeft {
		return 0
	}
	return (screenW - w) / 2
}

func drawDigits(c *canvas, f *font, clk Clock, h, m int, colon bool, area int) {
	tens := clk.Hour24 || h >= 10 // в 12-часовом режиме ведущий ноль часов не рисуем
	w := f.w + 2*f.gapColon + f.colonW() + f.w + f.gapDigit + f.w
	if tens {
		w += f.w + f.gapDigit
	}
	x := alignX(clk, w)
	y := (area - f.h) / 2
	if tens {
		c.draw(f.digits[h/10], x, y)
		x += f.w + f.gapDigit
	}
	c.draw(f.digits[h%10], x, y)
	x += f.w + f.gapColon
	switch {
	case colon:
		c.draw(f.colonOn, x, y)
	case f.colonOff != nil:
		c.draw(f.colonOff, x, y)
	}
	x += f.colonW() + f.gapColon
	c.draw(f.digits[m/10], x, y)
	x += f.w + f.gapDigit
	c.draw(f.digits[m%10], x, y)
}

// drawBinary — двоично-десятичные столбики: младший разряд снизу, у десятков часов 2 разряда,
// у десятков минут 3. Погашенные разряды видны тускло, чтобы читалась сетка.
func drawBinary(c *canvas, clk Clock, h, m int, colon bool, area int) {
	const bw = 4
	bh, gap := 3, 1
	if area < screenH {
		bh, gap = 2, 2
	}
	total := 4*bh + 3*gap
	y0 := (area - total) / 2
	rowY := func(bit int) int { return y0 + (3-bit)*(bh+gap) } // bit 0 внизу
	w := bw + 1 + bw + 2 + 1 + 2 + bw + 1 + bw
	x := alignX(clk, w)
	col := func(x, v, bits int) {
		for b := 0; b < bits; b++ {
			lv := uint8(lvOffB)
			if v>>b&1 == 1 {
				lv = lvFull
			}
			for dy := 0; dy < bh; dy++ {
				for dx := 0; dx < bw; dx++ {
					c.set(x+dx, rowY(b)+dy, lv)
				}
			}
		}
	}
	col(x, h/10, 2)
	col(x+bw+1, h%10, 4)
	cx := x + 2*bw + 1 + 2
	if colon {
		c.set(cx, rowY(2)+bh/2, lvFull)
		c.set(cx, rowY(1)+bh/2, lvFull)
	}
	col(cx+3, m/10, 3)
	col(cx+3+bw+1, m%10, 4)
}

// drawBars — часы и минуты полосами во всю ширину с рисками по четвертям
// (часы: 0/6/12/18/24 или 0/3/6/9/12, минуты: 0/15/30/45/60). Край полосы сглажен.
func drawBars(c *canvas, clk Clock, hh, mm int, sec float64) {
	span := 24.0
	if !clk.Hour24 {
		span = 12
	}
	hf := (float64(hh%int(span)) + float64(mm)/60) / span
	mf := (float64(mm) + sec/60) / 60
	bar := func(f float64, y0, rows int) {
		for x := 0; x < screenW; x++ {
			v := level(f*screenW-float64(x), lvFull)
			if v < lvTrack {
				v = lvTrack
			}
			for y := y0; y < y0+rows; y++ {
				c.set(x, y, v)
			}
		}
	}
	ticks := func(y int) {
		for k := 0; k <= 4; k++ {
			c.set(k*6, y, lvTick)
		}
	}
	ticks(1)
	bar(hf, 2, 5) // часы толще, как часовая стрелка короче
	bar(mf, 9, 4)
	ticks(13)
}

// ---------- текст ----------

// asciiFrame — кадр как ASCII: каждый пиксель два символа, чтобы пропорции были как на экране.
func asciiFrame(f Frame) string {
	var b strings.Builder
	border := "+" + strings.Repeat("-", screenW*2) + "+\n"
	b.WriteString(border)
	for _, row := range f {
		b.WriteByte('|')
		for _, v := range row {
			switch {
			case v == 0:
				b.WriteString("  ")
			case v < 48:
				b.WriteString("..")
			case v < 128:
				b.WriteString("++")
			case v < 200:
				b.WriteString("oo")
			default:
				b.WriteString("##")
			}
		}
		b.WriteString("|\n")
	}
	b.WriteString(border)
	return b.String()
}
