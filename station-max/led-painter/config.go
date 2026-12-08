package main

// Правила подсветки: какая сцена как выглядит. Файл пишет веб-панель Bridge (вкладка «Кольцо»),
// led-painter перечитывает его сам, перезапуск не нужен. Нет файла — работает как v4:
// ход нейросети малахитовый, всё остальное у Алисы.

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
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
)

// Эффекты.
const (
	fxAlice   = "alice"   // не трогать: кольцо у Алисы
	fxRecolor = "recolor" // анимация Алисы в своём цвете
	fxSolid   = "solid"   // ровный цвет
	fxBreathe = "breathe" // плавное «дыхание»
	fxSpin    = "spin"    // бегущий огонёк
	fxOff     = "off"     // погасить (спрятать анимацию Алисы)
)

type sceneCfg struct {
	Effect  string `json:"effect"`
	Color   string `json:"color,omitempty"`
	Level   int    `json:"level,omitempty"`    // яркость эффекта, 1..100
	SpeedMS int    `json:"speed_ms,omitempty"` // период анимации
}

type flashCfg struct {
	Effect  string `json:"effect"` // none | flash
	Color   string `json:"color,omitempty"`
	Level   int    `json:"level,omitempty"`
	Count   int    `json:"count,omitempty"`    // сколько вспышек
	SpeedMS int    `json:"speed_ms,omitempty"` // длительность одной вспышки
}

type ledConfig struct {
	Enabled    bool                `json:"enabled"`
	Brightness int                 `json:"brightness"` // общий множитель, 1..100
	Scenes     map[string]sceneCfg `json:"scenes"`
	Flashes    map[string]flashCfg `json:"flashes"`
	Personas   map[string]string   `json:"personas"` // правило маршрутизации → цвет хода нейросети
}

// look — готовый к отрисовке вид кольца.
type look struct {
	effect  string
	r, g, b float64
	level   float64
	period  time.Duration
}

// plan — что показывать в текущей сцене. В простое вид зависит от того, рисует ли Алиса:
// quiet — пока она молчит, alice — пока рисует. nil значит «кольцо у Алисы».
type plan struct {
	idle         bool
	quiet, alice *look
}

func (p *plan) empty() bool { return p == nil || (p.quiet == nil && p.alice == nil) }

func defaultConfig() ledConfig {
	color := fmt.Sprintf("#%02X%02X%02X", clampByte(envI("QUASAR_LED_R", 11)), clampByte(envI("QUASAR_LED_G", 218)), clampByte(envI("QUASAR_LED_B", 81)))
	llm := sceneCfg{Effect: fxRecolor, Color: color, Level: 100}
	return ledConfig{
		Enabled:    true,
		Brightness: 100,
		Scenes: map[string]sceneCfg{
			scIdle: {Effect: fxAlice}, scAlice: {Effect: fxAlice},
			scThinking: llm, scSpeaking: llm, scFollow: llm,
		},
		Flashes:  map[string]flashCfg{},
		Personas: map[string]string{},
	}
}

func clampByte(v int) int { return max(0, min(255, v)) }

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
	var file ledConfig
	file.Enabled, file.Brightness = true, 100
	if err := json.Unmarshal(raw, &file); err != nil {
		return cfg, err
	}
	// Сцены, которых в файле нет, остаются по умолчанию.
	for name, scene := range file.Scenes {
		cfg.Scenes[name] = scene
	}
	cfg.Enabled, cfg.Brightness = file.Enabled, file.Brightness
	if file.Flashes != nil {
		cfg.Flashes = file.Flashes
	}
	if file.Personas != nil {
		cfg.Personas = file.Personas
	}
	if cfg.Brightness < 1 || cfg.Brightness > 100 {
		cfg.Brightness = 100
	}
	return cfg, nil
}

func parseColor(s string) (r, g, b float64, ok bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if len(s) != 6 {
		return
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return
	}
	return float64(v >> 16 & 255), float64(v >> 8 & 255), float64(v & 255), true
}

func (c *ledConfig) gain() float64 { return float64(c.Brightness) / 100 }

// sceneLook превращает настройку сцены в вид. nil — кольцо остаётся у Алисы.
func (c *ledConfig) sceneLook(s sceneCfg, color string) *look {
	if s.Effect == "" || s.Effect == fxAlice {
		return nil
	}
	l := &look{effect: s.Effect, level: 1, period: 3 * time.Second}
	if s.Level >= 1 && s.Level <= 100 {
		l.level = float64(s.Level) / 100
	}
	if s.SpeedMS >= 200 && s.SpeedMS <= 20000 {
		l.period = time.Duration(s.SpeedMS) * time.Millisecond
	}
	if color == "" {
		color = s.Color
	}
	if s.Effect != fxOff {
		var ok bool
		if l.r, l.g, l.b, ok = parseColor(color); !ok {
			l.r, l.g, l.b = 11, 218, 81
		}
	}
	l.level *= c.gain()
	return l
}

// plan возвращает, что показывать в сцене scene; rule — правило маршрутизации хода нейросети.
func (c *ledConfig) plan(scene, rule string) *plan {
	if !c.Enabled {
		return nil
	}
	if scene == scIdle {
		p := &plan{idle: true, quiet: c.sceneLook(c.Scenes[scIdle], ""), alice: c.sceneLook(c.Scenes[scAlice], "")}
		// В тишине перекрашивать нечего: «анимация Алисы в своём цвете» без Алисы — тёмное кольцо.
		if p.quiet != nil && p.quiet.effect == fxRecolor {
			p.quiet = nil
		}
		if p.empty() {
			return nil
		}
		return p
	}
	l := c.sceneLook(c.Scenes[scene], c.Personas[rule])
	if l == nil {
		return nil
	}
	return &plan{quiet: l, alice: l}
}

// flashLook возвращает вспышку для события или nil, если она не настроена.
func (c *ledConfig) flashLook(event string) *flash {
	f, ok := c.Flashes[event]
	if !c.Enabled || !ok || f.Effect != "flash" {
		return nil
	}
	return c.makeFlash(f)
}

func (c *ledConfig) makeFlash(f flashCfg) *flash {
	out := &flash{level: c.gain(), count: 2, period: 350 * time.Millisecond}
	var ok bool
	if out.r, out.g, out.b, ok = parseColor(f.Color); !ok {
		out.r, out.g, out.b = 255, 40, 40
	}
	if f.Level >= 1 && f.Level <= 100 {
		out.level *= float64(f.Level) / 100
	}
	if f.Count >= 1 && f.Count <= 10 {
		out.count = f.Count
	}
	if f.SpeedMS >= 100 && f.SpeedMS <= 3000 {
		out.period = time.Duration(f.SpeedMS) * time.Millisecond
	}
	return out
}

// flash — короткая вспышка поверх текущей сцены.
type flash struct {
	r, g, b float64
	level   float64
	count   int
	period  time.Duration
	start   time.Time
}

func (f *flash) total() time.Duration { return time.Duration(f.count) * f.period }

// render рисует кадр вида в dst (R,G,B на сегмент). src — текущий кадр Алисы, t — время анимации,
// scale — яркость кольца, которую выставила Алиса.
func (l *look) render(src, dst []byte, t time.Duration, scale float64) {
	n := len(dst) / 3
	k := l.level * scale
	set := func(i int, v float64) {
		v = math.Max(0, math.Min(1, v)) * k
		dst[i*3] = byte(math.Round(l.r * v))
		dst[i*3+1] = byte(math.Round(l.g * v))
		dst[i*3+2] = byte(math.Round(l.b * v))
	}
	phase := float64(t%l.period) / float64(l.period)
	for i := 0; i < n; i++ {
		switch l.effect {
		case fxRecolor:
			set(i, float64(max(src[i*3], max(src[i*3+1], src[i*3+2])))/255)
		case fxSolid:
			set(i, 1)
		case fxBreathe:
			set(i, 0.12+0.88*(0.5-0.5*math.Cos(2*math.Pi*phase)))
		case fxSpin:
			// Огонёк с хвостом в треть кольца.
			d := math.Mod(phase*float64(n)-float64(i)+float64(2*n), float64(n))
			v := 1 - d/(float64(n)/3)
			set(i, v*v*sign(v))
		default: // fxOff
			set(i, 0)
		}
	}
}

func sign(v float64) float64 {
	if v < 0 {
		return 0
	}
	return 1
}

// render рисует вспышку: половину периода горит, половину темно.
func (f *flash) render(dst []byte, since time.Duration, scale float64) {
	on := since%f.period < f.period/2
	v := 0.0
	if on {
		v = f.level * scale
	}
	for i := 0; i+2 < len(dst); i += 3 {
		dst[i], dst[i+1], dst[i+2] = byte(math.Round(f.r*v)), byte(math.Round(f.g*v)), byte(math.Round(f.b*v))
	}
}

// preview — просьба панели показать вид на кольце прямо сейчас.
type preview struct {
	Scene   *sceneCfg `json:"scene,omitempty"`
	Flash   *flashCfg `json:"flash,omitempty"`
	Seconds int       `json:"seconds,omitempty"`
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
	if json.Unmarshal(raw, &p) != nil || (p.Scene == nil && p.Flash == nil) {
		return nil
	}
	if p.Seconds < 1 || p.Seconds > 15 {
		p.Seconds = 4
	}
	return &p
}
