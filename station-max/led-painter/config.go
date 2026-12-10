package main

// Правила подсветки: какой вид у каждой сцены. Файл пишет веб-панель Bridge (вкладка «Кольцо»),
// led-painter перечитывает его сам, перезапуск не нужен. Нет файла — работает как v4:
// ход нейросети малахитовый, всё остальное у Алисы.
//
// Вид складывается из трёх независимых частей:
//
//	цвет      — одна или несколько точек градиента, разложенных по кругу или сменяющихся во времени;
//	форма     — всё кольцо, огоньки с хвостом, дуги или анимация Алисы (яркость от неё, цвет свой);
//	движение  — вращение, дыхание и мерцание, включаются по отдельности.

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Сцены: что сейчас происходит на колонке.
const (
	scIdle     = "idle"         // тишина, Алиса ничего не рисует
	scAlice    = "alice_active" // Алиса рисует сама: слово активации, её ответ, громкость, таймер
	scThinking = "llm_thinking" // Bridge отдал фразу нейросети, ответа ещё нет
	scSpeaking = "llm_speaking" // нейросеть отвечает
	scFollow   = "llm_followup" // колонка слушает продолжение после ответа нейросети
	scScreen   = "screen_clock" // на экране свои часы Bridge: SDK держит кольцо в анимации «говорит»
)

const (
	ownAlice = "alice" // кольцо у Алисы, не трогаем
	ownMine  = "mine"  // свой вид
	ownOff   = "off"   // погасить (спрятать анимацию Алисы)

	shFull  = "full"
	shComet = "comet"
	shArc   = "arc"
	shAlice = "alice"

	fxFlash  = "flash"  // две вспышки
	fxSweep  = "sweep"  // проход по кругу
	fxRipple = "ripple" // волна от верха в обе стороны
)

type stopCfg struct {
	At    float64 `json:"at"` // место на кольце или в цикле, 0..1
	Color string  `json:"color"`
}

type sceneCfg struct {
	Owner   string    `json:"owner"`
	Colors  []stopCfg `json:"colors"`
	Spread  string    `json:"spread"`   // ring | time
	CycleMS int       `json:"cycle_ms"` // полный цикл смены цветов
	Shape   string    `json:"shape"`
	Count   int       `json:"count"` // сколько огоньков или дуг
	Size    int       `json:"size"`  // длина хвоста или дуги, % кольца
	Rotate  struct {
		On       bool `json:"on"`
		PeriodMS int  `json:"period_ms"`
		Dir      int  `json:"dir"` // 1 по часовой, -1 против
	} `json:"rotate"`
	Breathe struct {
		On       bool `json:"on"`
		PeriodMS int  `json:"period_ms"`
		Depth    int  `json:"depth"` // %
	} `json:"breathe"`
	Sparkle struct {
		On     bool `json:"on"`
		Amount int  `json:"amount"` // %
	} `json:"sparkle"`
	Level int `json:"level"` // яркость вида, 1..100
}

type eventCfg struct {
	On     bool   `json:"on"`
	Effect string `json:"effect"`
	Color  string `json:"color"`
	Level  int    `json:"level"`
}

type ledConfig struct {
	Version    int                 `json:"version"`
	Enabled    bool                `json:"enabled"`
	Brightness int                 `json:"brightness"` // общий множитель, 1..100
	FadeMS     int                 `json:"fade_ms"`    // плавный переход между видами
	Gamma      bool                `json:"gamma"`      // цвета как на экране (гамма-коррекция под светодиоды)
	Offset     int                 `json:"offset"`     // на сколько сегментов повёрнут «верх» кольца
	Mirror     bool                `json:"mirror"`     // сегменты идут против часовой стрелки
	Scenes     map[string]sceneCfg `json:"scenes"`
	Events     map[string]eventCfg `json:"events"`
	Personas   map[string]struct {
		Colors []stopCfg `json:"colors"`
	} `json:"personas"` // правило маршрутизации → цвета хода нейросети
}

func clampInt(v, lo, hi, def int) int {
	if v < lo || v > hi {
		return def
	}
	return v
}

func defaultColor() string {
	c := func(name string, def int) int { return max(0, min(255, envI(name, def))) }
	return fmt.Sprintf("#%02X%02X%02X", c("QUASAR_LED_R", 11), c("QUASAR_LED_G", 218), c("QUASAR_LED_B", 81))
}

func defaultConfig() ledConfig {
	llm := sceneCfg{Owner: ownMine, Colors: []stopCfg{{Color: defaultColor()}}, Shape: shAlice, Level: 100}
	return ledConfig{
		Version: 2, Enabled: true, Brightness: 100, FadeMS: 320,
		Scenes: map[string]sceneCfg{
			scIdle: {Owner: ownAlice}, scAlice: {Owner: ownAlice},
			scThinking: llm, scSpeaking: llm, scFollow: llm,
			scScreen: {Owner: ownOff},
		},
		Events: map[string]eventCfg{},
	}
}

// loadConfig читает файл правил. Нет файла — настройки по умолчанию, это не ошибка.
func loadConfig(path string) (ledConfig, error) {
	cfg := defaultConfig()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	file := ledConfig{Enabled: true}
	if err := json.Unmarshal(raw, &file); err != nil {
		return cfg, err
	}
	if file.Version != 2 {
		// Файл первой версии Bridge сам переписывает в новый формат при запуске.
		return cfg, fmt.Errorf("правила версии %d, нужна 2: Bridge преобразует файл при запуске", file.Version)
	}
	// Сцены, которых в файле нет, остаются по умолчанию.
	for name, scene := range file.Scenes {
		cfg.Scenes[name] = scene
	}
	cfg.Enabled, cfg.Gamma, cfg.Mirror = file.Enabled, file.Gamma, file.Mirror
	cfg.Brightness = clampInt(file.Brightness, 1, 100, 100)
	cfg.FadeMS = clampInt(file.FadeMS, 0, 2000, 320)
	cfg.Offset = clampInt(file.Offset, 0, 23, 0)
	if file.Events != nil {
		cfg.Events = file.Events
	}
	cfg.Personas = file.Personas
	return cfg, nil
}

func parseColor(s string) (c [3]float64, ok bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(s) != 6 {
		return
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return
	}
	return [3]float64{float64(v >> 16 & 255), float64(v >> 8 & 255), float64(v & 255)}, true
}

// ledColor переводит цвет из файла в значения для светодиодов. С гаммой цвет ближе к тому,
// что видно на экране; без неё байты идут на светодиоды как есть (так было до v6).
func (c *ledConfig) ledColor(hex string, def [3]float64) [3]float64 {
	rgb, ok := parseColor(hex)
	if !ok {
		rgb = def
	}
	if c.Gamma {
		for i := range rgb {
			rgb[i] = 255 * math.Pow(rgb[i]/255, 2.2)
		}
	}
	return rgb
}

func (c *ledConfig) gain() float64 { return float64(c.Brightness) / 100 }

type lookStop struct {
	at  float64
	rgb [3]float64
}

// look — готовый к отрисовке вид кольца.
type look struct {
	dark    bool // погасить
	stops   []lookStop
	byTime  bool
	cycle   time.Duration
	shape   string
	count   int
	size    float64       // доля кольца
	rotate  time.Duration // 0 — стоит
	dir     float64
	breathe time.Duration // 0 — выключено
	depth   float64
	sparkle float64 // 0 — выключено
	level   float64
	wiring
	demo bool // предпросмотр: если Алиса молчит, показать её анимацию условно
}

// wiring — как сегменты из расчёта ложатся на настоящие светодиоды.
type wiring struct {
	offset int
	mirror bool
}

func (w wiring) phys(i, n int) int {
	if w.mirror {
		i = -i
	}
	return ((i+w.offset)%n + n) % n
}

// animated — вид меняется сам по себе, без кадров Алисы.
func (l *look) animated() bool {
	return !l.dark && (l.rotate > 0 || l.breathe > 0 || l.sparkle > 0 || l.demo || (l.byTime && len(l.stops) > 1))
}

// plan — что показывать в текущей сцене. В простое вид зависит от того, рисует ли Алиса:
// quiet — пока она молчит, alice — пока рисует. nil значит «кольцо у Алисы».
type plan struct {
	idle         bool
	quiet, alice *look
}

func (p *plan) empty() bool { return p == nil || (p.quiet == nil && p.alice == nil) }

// sceneLook превращает настройку сцены в вид. nil — кольцо остаётся у Алисы.
// colors, если заданы, заменяют цвета сцены (цвет по правилу маршрутизации).
func (c *ledConfig) sceneLook(s sceneCfg, colors []stopCfg) *look {
	l := &look{wiring: wiring{c.Offset, c.Mirror}}
	switch s.Owner {
	case ownOff:
		l.dark = true
		return l
	case ownMine:
	default:
		return nil
	}
	if len(colors) == 0 {
		colors = s.Colors
	}
	malachite := [3]float64{11, 218, 81}
	for _, stop := range colors {
		l.stops = append(l.stops, lookStop{math.Mod(math.Mod(stop.At, 1)+1, 1), c.ledColor(stop.Color, malachite)})
	}
	if len(l.stops) == 0 {
		l.stops = []lookStop{{0, c.ledColor("", malachite)}}
	}
	sort.SliceStable(l.stops, func(i, j int) bool { return l.stops[i].at < l.stops[j].at })
	l.byTime = s.Spread == "time"
	l.cycle = time.Duration(clampInt(s.CycleMS, 500, 60000, 6000)) * time.Millisecond
	l.shape = s.Shape
	if l.shape != shComet && l.shape != shArc && l.shape != shAlice {
		l.shape = shFull
	}
	l.count = clampInt(s.Count, 1, 6, 1)
	l.size = float64(clampInt(s.Size, 5, 100, 35)) / 100
	l.dir = 1
	if s.Rotate.Dir < 0 {
		l.dir = -1
	}
	if s.Rotate.On {
		l.rotate = time.Duration(clampInt(s.Rotate.PeriodMS, 300, 30000, 3000)) * time.Millisecond
	}
	if s.Breathe.On {
		l.breathe = time.Duration(clampInt(s.Breathe.PeriodMS, 500, 20000, 3000)) * time.Millisecond
		l.depth = float64(clampInt(s.Breathe.Depth, 10, 100, 80)) / 100
	}
	if s.Sparkle.On {
		l.sparkle = float64(clampInt(s.Sparkle.Amount, 10, 100, 50)) / 100
	}
	l.level = float64(clampInt(s.Level, 1, 100, 100)) / 100 * c.gain()
	return l
}

// plan возвращает, что показывать в сцене scene; rule — правило маршрутизации хода нейросети.
func (c *ledConfig) plan(scene, rule string) *plan {
	if !c.Enabled {
		return nil
	}
	if scene == scIdle {
		quiet := c.Scenes[scIdle]
		if quiet.Owner == ownOff {
			quiet.Owner = ownAlice // в тишине кольцо и так тёмное
		}
		if quiet.Shape == shAlice {
			quiet.Shape = shFull // в тишине Алиса ничего не рисует
		}
		p := &plan{idle: true, quiet: c.sceneLook(quiet, nil), alice: c.sceneLook(c.Scenes[scAlice], nil)}
		if p.empty() {
			return nil
		}
		return p
	}
	l := c.sceneLook(c.Scenes[scene], c.Personas[rule].Colors)
	if l == nil {
		return nil
	}
	return &plan{quiet: l, alice: l}
}

func frac(x float64) float64 { return x - math.Floor(x) }

// gradient — цвет в точке p замкнутого градиента: после последней точки он возвращается к первой.
func (l *look) gradient(p float64) [3]float64 {
	s := l.stops
	if len(s) == 1 {
		return s[0].rgb
	}
	p = frac(p)
	from, to := s[len(s)-1], s[0]
	for i := range s {
		if p < s[i].at {
			to, from = s[i], s[(i-1+len(s))%len(s)]
			break
		}
	}
	span := frac(to.at - from.at)
	if span == 0 {
		span = 1
	}
	k := frac(p-from.at) / span
	return [3]float64{from.rgb[0] + (to.rgb[0]-from.rgb[0])*k, from.rgb[1] + (to.rgb[1]-from.rgb[1])*k, from.rgb[2] + (to.rgb[2]-from.rgb[2])*k}
}

func noise(i, step int) float64 {
	return frac(math.Sin(float64(i)*127.1+float64(step)*311.7) * 43758.5453)
}

// demoAlice — условная анимация Алисы для предпросмотра, когда настоящая молчит.
func demoAlice(p, t float64) float64 {
	return 0.35 + 0.65*(0.5+0.5*math.Sin(2*math.Pi*(t/1.6-p)))
}

// render рисует кадр вида в dst (R,G,B на сегмент). src — текущий кадр Алисы, t — время анимации,
// scale — яркость кольца, которую выставила Алиса.
func (l *look) render(src, dst []byte, t time.Duration, scale float64) {
	n := len(dst) / 3
	if l.dark {
		clear(dst)
		return
	}
	sec := t.Seconds()
	turn := 0.0
	if l.rotate > 0 {
		turn = sec / l.rotate.Seconds() * l.dir
	}
	moving := l.shape == shComet || l.shape == shArc
	demo := l.demo && l.shape == shAlice && allZero(src)
	gain := l.level * scale
	if l.breathe > 0 {
		gain *= 1 - l.depth*(0.5+0.5*math.Cos(2*math.Pi*sec/l.breathe.Seconds()))
	}
	for i := 0; i < n; i++ {
		p, o := float64(i)/float64(n), l.phys(i, n)*3
		var c [3]float64
		switch {
		case l.byTime:
			c = l.gradient(sec / l.cycle.Seconds())
		case moving:
			c = l.gradient(p)
		default:
			c = l.gradient(p - turn)
		}
		v := 1.0
		switch l.shape {
		case shAlice:
			v = float64(max(src[o], max(src[o+1], src[o+2]))) / 255
			if demo {
				v = demoAlice(p, sec)
			}
		case shComet, shArc:
			v = 0
			for k := 0; k < l.count; k++ {
				head := turn + float64(k)/float64(l.count)
				if l.shape == shComet {
					behind := frac(head - p)
					if l.dir < 0 {
						behind = frac(p - head)
					}
					if behind < l.size {
						v = math.Max(v, (1-behind/l.size)*(1-behind/l.size))
					}
				} else {
					away := math.Abs(frac(p-head+0.5) - 0.5)
					v = math.Max(v, math.Max(0, math.Min(1, (l.size/2-away)*float64(n)+0.5)))
				}
			}
		}
		if l.sparkle > 0 {
			v *= 1 - l.sparkle*noise(i, int(sec*12))
		}
		v *= gain
		for ch := 0; ch < 3; ch++ {
			dst[o+ch] = byte(math.Round(math.Max(0, math.Min(255, c[ch]*v))))
		}
	}
}

// fx — короткий эффект события поверх текущего вида.
type fx struct {
	kind  string
	rgb   [3]float64
	level float64
	start time.Time
	wiring
}

func (c *ledConfig) makeFX(e eventCfg) *fx {
	f := &fx{kind: e.Effect, rgb: c.ledColor(e.Color, [3]float64{255, 59, 48}), wiring: wiring{c.Offset, c.Mirror}}
	if f.kind != fxSweep && f.kind != fxRipple {
		f.kind = fxFlash
	}
	f.level = float64(clampInt(e.Level, 1, 100, 100)) / 100 * c.gain()
	return f
}

// eventFX возвращает эффект для события или nil, если он не настроен.
func (c *ledConfig) eventFX(event string) *fx {
	e, ok := c.Events[event]
	if !c.Enabled || !ok || !e.On {
		return nil
	}
	return c.makeFX(e)
}

func (f *fx) total() time.Duration {
	switch f.kind {
	case fxSweep:
		return 940 * time.Millisecond
	case fxRipple:
		return 1190 * time.Millisecond
	}
	return 700 * time.Millisecond
}

// apply накладывает эффект на кадр dst: где эффект в полную силу, виден только его цвет.
func (f *fx) apply(dst []byte, since time.Duration, scale float64) {
	n := len(dst) / 3
	ms := float64(since.Milliseconds())
	for i := 0; i < n; i++ {
		p, e := float64(i)/float64(n), 0.0
		switch f.kind {
		case fxSweep:
			if behind := ms/750 - p; behind >= 0 && behind < 0.25 {
				e = 1 - behind/0.25
			}
		case fxRipple:
			front := ms / 950
			dist := math.Min(p, 1-p) * 2
			e = math.Max(0, 1-math.Abs(dist-front)/0.28) * math.Max(0, math.Min(1, 1.25-front))
		default:
			if int(ms)%350 < 175 {
				e = 1
			}
		}
		o := f.phys(i, n) * 3
		for ch := 0; ch < 3; ch++ {
			base := float64(dst[o+ch])
			dst[o+ch] = byte(math.Round(base + (math.Min(255, f.rgb[ch]*f.level*scale)-base)*e))
		}
	}
}

// preview — просьба панели показать вид на кольце прямо сейчас. Подгонка и гамма приходят
// вместе с просьбой: панель показывает ещё не сохранённые правки.
type preview struct {
	Scene      *sceneCfg `json:"scene,omitempty"`
	Event      *eventCfg `json:"event,omitempty"`
	Seconds    int       `json:"seconds,omitempty"`
	Brightness int       `json:"brightness,omitempty"`
	Gamma      bool      `json:"gamma,omitempty"`
	Offset     int       `json:"offset,omitempty"`
	Mirror     bool      `json:"mirror,omitempty"`
	Stop       bool      `json:"stop,omitempty"` // убрать предпросмотр
}

// takePreview читает и удаляет файл просьбы. Старый файл (остался от прошлого запуска) пропускает.
func takePreview(path string) *preview {
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	raw, err := os.ReadFile(path)
	os.Remove(path)
	if err != nil || time.Since(st.ModTime()) > 15*time.Second {
		return nil
	}
	var p preview
	if json.Unmarshal(raw, &p) != nil || (p.Scene == nil && p.Event == nil && !p.Stop) {
		return nil
	}
	p.Seconds = clampInt(p.Seconds, 1, 30, 5)
	return &p
}
