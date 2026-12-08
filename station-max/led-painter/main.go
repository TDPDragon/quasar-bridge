// led-painter v4: красит кольцо Станции Макс в малахитовый на время хода нейросети
// и возвращает кольцо Алисе, как только ход закончился.
//
// Как устроено кольцо (проверено 2026-12-08, в т.ч. по дизассемблеру quasar_led_ring.ko):
//   - 24 сегмента RGB = 72 LED-узла /sys/class/leds/station2:{red,green,blue}:ringN.
//   - Алиса (com.yandex.io.sdk) рисует кадры в framebuffer /dev/graphics/fb5 (24x1, B,G,R).
//     Модуль quasar_led_ring на каждый pan (и на каждый close fb5) выводит ТЕКУЩИЙ кадр
//     на все узлы, у которых стоит триггер led_ring_fb, с поправкой на яркость
//     /sys/class/backlight/fb5. Узлы без триггера он пропускает.
//   - Запись в brightness узла идёт на чип напрямую.
//   - ГЛАВНАЯ ЛОВУШКА: запись «0» в brightness сама снимает с узла триггер (так устроен
//     led-class в ядре). v3 писал нули, не возвращая триггер, и навсегда отбирал сегменты
//     у Алисы — отсюда «painter глушит Алису».
//
// Что делает v4:
//   - В простое НЕ делает ничего: триггеры у Алисы, в кольцо не пишет, fb не опрашивает.
//   - На ход нейросети (см. turns.go) ЗАХВАТЫВАЕТ кольцо: снимает триггер со всех 72 узлов
//     и зеркалит кадры Алисы из fb5 в малахитовом (яркость по сегментам та же, анимация та же).
//     Если Алиса ничего не рисует — кольцо тёмное, никакого «дыхания».
//   - В конце хода ВОЗВРАЩАЕТ кольцо: ставит led_ring_fb на все узлы и «пинает» fb5
//     (open+close → модуль сам выводит текущий кадр Алисы в её цветах). После договорённого
//     ответа отпускает с задержкой 0,4 с: колонка через ~0,1 с сама начинает слушать
//     продолжение, и кольцо остаётся зелёным без мигания на стыке.
//   - При выходе (SIGTERM/SIGINT/SIGHUP, паника) кольцо тоже возвращается. Если процесс убит
//     насмерть (kill -9), триггеры вернёт watchdog.sh или следующий запуск.
//
// Режимы:  led-painter            демон (следит за bridge.log)
//
//	led-painter -test 5    захватить кольцо на 5 с (ровный малахит, если Алиса молчит) и вернуть
//	led-painter -status    показать, чьи сейчас узлы
//	led-painter -restore   вернуть все узлы Алисе
//	led-painter -replay F  прогнать лог F через разбор ходов (кольцо не трогает)
package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	version   = "v4"
	aliceTrig = "led_ring_fb"
)

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envI(k string, def int) int {
	if n, err := strconv.Atoi(env(k, "")); err == nil {
		return n
	}
	return def
}

var (
	logf   *os.File
	logTee bool // дублировать в stdout (ручные режимы)
)

func logln(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	line := time.Now().Format("2006-01-02 15:04:05.000 ") + msg + "\n"
	if logf != nil {
		logf.WriteString(line)
	}
	if logf == nil || logTee {
		os.Stdout.WriteString(line)
	}
}

// ---------- вход: кадр Алисы из fb5 ----------

type fbIn struct {
	path        string
	n           int // сегментов
	px          int // байт на пиксель
	ro, go_, bo int // смещение байта канала внутри пикселя
	mem         []byte
}

func openFB(path string) (*fbIn, error) {
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	d := &fbIn{path: path}
	var v [160]byte // struct fb_var_screeninfo
	const FBIOGET_VSCREENINFO = 0x4600
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), FBIOGET_VSCREENINFO, uintptr(unsafe.Pointer(&v[0]))); e != 0 {
		if os.Getenv("QUASAR_LED_FB_FAKE") == "" {
			return nil, fmt.Errorf("FBIOGET_VSCREENINFO: %v", e)
		}
		d.n, d.px, d.bo, d.go_, d.ro = 24, 3, 0, 1, 2 // обычный файл вместо fb: только для стенда на Mac
	} else {
		u := func(off int) int { return int(binary.LittleEndian.Uint32(v[off:])) }
		xres, yres, bpp := u(0), u(4), u(24)
		if bpp != 24 && bpp != 32 {
			return nil, fmt.Errorf("unsupported bpp %d", bpp)
		}
		d.n, d.px, d.ro, d.go_, d.bo = xres*yres, bpp/8, u(32)/8, u(44)/8, u(56)/8
	}
	if d.n <= 0 || d.n*d.px > 4096 {
		return nil, fmt.Errorf("unexpected fb geometry: %d px", d.n)
	}
	mem, err := syscall.Mmap(int(f.Fd()), 0, 4096, syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return nil, fmt.Errorf("mmap: %v", err)
	}
	d.mem = mem
	return d, nil
}

// read кладёт кадр Алисы в rgb (по 3 байта R,G,B на сегмент).
func (d *fbIn) read(rgb []byte) {
	for i := 0; i < d.n; i++ {
		o := i * d.px
		rgb[i*3], rgb[i*3+1], rgb[i*3+2] = d.mem[o+d.ro], d.mem[o+d.go_], d.mem[o+d.bo]
	}
}

// poke заставляет модуль кольца вывести текущий кадр fb на узлы с триггером:
// close() любого дескриптора fb5 → fb_release → fb_sync.
func (d *fbIn) poke() {
	if f, err := os.OpenFile(d.path, os.O_RDONLY, 0); err == nil {
		f.Close()
	}
}

// ---------- выход: sysfs ----------

type ring struct {
	bri   []int    // дескрипторы brightness, 3 на сегмент: red, green, blue
	trg   []int    // дескрипторы trigger
	paths []string // пути trigger (для чтения)
	last  []int    // что сейчас на чипе по нашим данным (-1 = не знаем)
}

func openRing(base string, n int) (*ring, error) {
	r := &ring{}
	for i := 0; i < n; i++ {
		for _, name := range []string{"red", "green", "blue"} {
			dir := fmt.Sprintf("%s/station2:%s:ring%d", base, name, i+1)
			b, err := syscall.Open(dir+"/brightness", syscall.O_WRONLY, 0)
			if err != nil {
				return nil, fmt.Errorf("%s/brightness: %v", dir, err)
			}
			t, err := syscall.Open(dir+"/trigger", syscall.O_WRONLY, 0)
			if err != nil {
				return nil, fmt.Errorf("%s/trigger: %v", dir, err)
			}
			r.bri, r.trg = append(r.bri, b), append(r.trg, t)
			r.paths = append(r.paths, dir+"/trigger")
			r.last = append(r.last, -1)
		}
	}
	return r, nil
}

// owner возвращает активный триггер узла: ядро отдаёт список, активный в [скобках].
func (r *ring) owner(i int) string {
	b, err := os.ReadFile(r.paths[i])
	if err != nil {
		return "?"
	}
	s := string(b)
	if a := strings.IndexByte(s, '['); a >= 0 {
		if z := strings.IndexByte(s[a:], ']'); z > 0 {
			return s[a+1 : a+z]
		}
	}
	return strings.TrimSpace(s)
}

// foreign — узлы, которыми Алиса сейчас НЕ управляет.
func (r *ring) foreign() []int {
	var out []int
	for i := range r.paths {
		if r.owner(i) != aliceTrig {
			out = append(out, i)
		}
	}
	return out
}

func (r *ring) setTrigger(i int, name string) error {
	_, err := syscall.Pwrite(r.trg[i], []byte(name), 0)
	return err
}

// capture забирает кольцо у Алисы и сразу выводит первый кадр rgb. Ядро при снятии триггера
// гасит узел, поэтому новое значение пишем тут же, узел за узлом: кольцо перекрашивается
// «волной» без тёмной паузы.
func (r *ring) capture(rgb []byte) (failed int) {
	for i := range r.trg {
		if r.setTrigger(i, "none") != nil {
			failed++
		}
		r.last[i] = 0
		if v := int(rgb[i]); v != 0 {
			syscall.Pwrite(r.bri[i], []byte(strconv.Itoa(v)), 0)
			r.last[i] = v
		}
	}
	return
}

// paint выводит кадр (только изменившиеся каналы). Вызывать только после capture:
// запись нуля снимает триггер.
func (r *ring) paint(rgb []byte) {
	for i, v := range rgb {
		if r.last[i] == int(v) {
			continue
		}
		syscall.Pwrite(r.bri[i], []byte(strconv.Itoa(int(v))), 0)
		r.last[i] = int(v)
	}
}

// giveBack возвращает Алисе узлы idx (nil = все) и просит модуль вывести её текущий кадр.
func (r *ring) giveBack(fb *fbIn, idx []int) (failed int) {
	if idx == nil {
		idx = make([]int, len(r.trg))
		for i := range idx {
			idx[i] = i
		}
	}
	for _, i := range idx {
		if r.setTrigger(i, aliceTrig) != nil {
			failed++
		}
		r.last[i] = -1
	}
	fb.poke()
	return
}

// ---------- painter ----------

type painter struct {
	in       *fbIn
	out      *ring
	r, g, b  float64       // целевой цвет
	fill     float64       // ровная заливка, когда Алиса ничего не рисует (0 = не трогать)
	fillWait time.Duration // сколько Алиса должна молчать, чтобы включилась заливка
	blDir    string        // /sys/class/backlight/fb5: общая яркость кольца, как у Алисы
	interval time.Duration

	want atomic.Bool
	hold atomic.Int64 // до какого момента (UnixNano) не отпускать кольцо после want=false
	quit atomic.Bool
	wake chan struct{}
	done chan struct{}
}

// set сообщает циклу, красить ли кольцо. linger > 0: отпустить не сразу, а через linger,
// если за это время не придёт новое set(true).
func (p *painter) set(on bool, why string, linger time.Duration) {
	p.hold.Store(0)
	if !on && linger > 0 {
		p.hold.Store(time.Now().Add(linger).UnixNano())
	}
	if p.want.Swap(on) != on {
		logln("malachite %v (%s)", on, why)
	} else {
		logln("  … %s", why)
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// scale — яркость кольца, которую выставила Алиса (ночной режим и т.п.).
func (p *painter) scale() float64 {
	rd := func(name string) float64 {
		b, err := os.ReadFile(p.blDir + "/" + name)
		if err != nil {
			return -1
		}
		v, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			return -1
		}
		return float64(v)
	}
	cur, mx := rd("brightness"), rd("max_brightness")
	if cur < 0 || mx <= 0 {
		return 1
	}
	return cur / mx
}

func allZero(b []byte) bool { return bytes.Count(b, []byte{0}) == len(b) }

// recolor: кадр Алисы → тот же кадр в нашем цвете. steady — ровная заливка вместо кадра.
func (p *painter) recolor(src, dst []byte, scale float64, steady bool) {
	for i := 0; i+2 < len(src); i += 3 {
		v := float64(max(src[i], max(src[i+1], src[i+2]))) / 255
		if steady {
			v = p.fill
		}
		v *= scale
		dst[i] = byte(math.Round(p.r * v))
		dst[i+1] = byte(math.Round(p.g * v))
		dst[i+2] = byte(math.Round(p.b * v))
	}
}

func (p *painter) checkOwners(when string) {
	if f := p.out.foreign(); len(f) > 0 {
		logln("%s: %d узлов не у Алисы, возвращаю", when, len(f))
		p.out.giveBack(p.in, f)
		if f = p.out.foreign(); len(f) > 0 {
			logln("%s: НЕ УДАЛОСЬ вернуть %d узлов", when, len(f))
		}
	}
}

func (p *painter) run() {
	defer close(p.done)
	size := p.in.n * 3
	cur, prev, out := make([]byte, size), make([]byte, size), make([]byte, size)
	captured := false
	var (
		since, darkFrom, scaleAt, quietFrom time.Time
		frames                              int
		dark                                time.Duration
		scale                               float64
		filled                              bool
	)
	release := func() {
		if !captured {
			return
		}
		captured = false
		if !darkFrom.IsZero() {
			dark += time.Since(darkFrom)
		}
		failed := p.out.giveBack(p.in, nil)
		left := len(p.out.foreign())
		logln("кольцо возвращено Алисе: держали %.1fs, кадров %d, темно %.1fs, ошибок записи %d, не у Алисы %d/%d",
			time.Since(since).Seconds(), frames, dark.Seconds(), failed, left, len(p.out.trg))
		if left > 0 {
			p.checkOwners("после возврата")
		}
	}
	defer func() {
		if x := recover(); x != nil {
			logln("panic: %v", x)
			release()
			os.Exit(3)
		}
	}()
	heal := time.NewTicker(60 * time.Second)
	defer heal.Stop()
	for {
		want := p.want.Load() || (captured && time.Now().UnixNano() < p.hold.Load())
		if p.quit.Load() || !want {
			release()
			if p.quit.Load() {
				return
			}
			select {
			case <-p.wake:
			case <-heal.C:
				p.checkOwners("проверка в простое")
			}
			continue
		}
		now := time.Now()
		first := !captured
		if first || now.Sub(scaleAt) > 500*time.Millisecond {
			if s := p.scale(); s != scale {
				scale, first = s, true
			}
			scaleAt = now
		}
		p.in.read(cur)
		if !captured {
			p.recolor(cur, out, scale, false)
			if failed := p.out.capture(out); failed > 0 {
				logln("захват: %d узлов не отдали триггер", failed)
			}
			captured, since, frames, dark, darkFrom = true, now, 0, 0, time.Time{}
			quietFrom, filled = time.Time{}, false
		}
		if !allZero(cur) {
			quietFrom = time.Time{}
		} else if quietFrom.IsZero() {
			quietFrom = now
		}
		steady := p.fill > 0 && !quietFrom.IsZero() && now.Sub(quietFrom) >= p.fillWait
		if first || steady != filled || !bytes.Equal(cur, prev) {
			copy(prev, cur)
			filled = steady
			p.recolor(cur, out, scale, steady)
			p.out.paint(out)
			frames++
			if allZero(out) {
				if darkFrom.IsZero() {
					darkFrom = now
				}
			} else if !darkFrom.IsZero() {
				dark += now.Sub(darkFrom)
				darkFrom = time.Time{}
			}
		}
		time.Sleep(p.interval)
	}
}

// stop возвращает кольцо и ждёт завершения цикла.
func (p *painter) stop() {
	p.quit.Store(true)
	select {
	case p.wake <- struct{}{}:
	default:
	}
	select {
	case <-p.done:
	case <-time.After(3 * time.Second):
		logln("painter не остановился за 3 с")
	}
}

// ---------- bridge.log ----------

func follow(path string, lines chan<- string) {
	var f *os.File
	var rd *bufio.Reader
	var lastSize int64
	open := func() {
		if f != nil {
			f.Close()
		}
		var err error
		f, err = os.Open(path)
		if err != nil {
			f, rd = nil, nil
			return
		}
		f.Seek(0, 2)
		rd = bufio.NewReaderSize(f, 1<<16)
		if st, e := f.Stat(); e == nil {
			lastSize = st.Size()
		}
	}
	open()
	var partial string
	for {
		if rd == nil {
			time.Sleep(500 * time.Millisecond)
			open()
			continue
		}
		line, err := rd.ReadString('\n')
		partial += line
		if err == nil {
			lines <- partial
			partial = ""
			continue
		}
		if st, e := os.Stat(path); e == nil {
			if st.Size() < lastSize {
				partial = ""
				open()
				continue
			}
			lastSize = st.Size()
		}
		time.Sleep(30 * time.Millisecond)
	}
}

// ---------- запуск ----------

func replay(path string, followWin time.Duration) int {
	f, err := os.Open(path)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer f.Close()
	tr := &tracker{followWin: followWin}
	rd := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := rd.ReadString('\n')
		if on, why, changed, _ := tr.feed(line, time.Now()); changed {
			ts := ""
			if i := strings.Index(line, `"time":"`); i >= 0 && len(line) > i+31 {
				ts = line[i+19 : i+31]
			}
			fmt.Printf("%s malachite %-5v %s\n", ts, on, why)
		}
		if err != nil {
			return 0
		}
	}
}

var lockFile *os.File // держим открытым до конца процесса: замок живёт, пока жив дескриптор

func lock(path string) bool {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0666)
	if err != nil {
		return true // нет каталога для замка — не мешаем работать
	}
	lockFile = f
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

func main() {
	if os.Getenv("TZ") == "" {
		time.Local = time.FixedZone("MSK", 3*3600) // на Android нет zoneinfo
	}
	mode, arg := "", ""
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	if len(os.Args) > 2 {
		arg = os.Args[2]
	}
	followWin := time.Duration(envI("QUASAR_LED_FOLLOW_MS", 1500)) * time.Millisecond
	if mode == "-replay" {
		os.Exit(replay(arg, followWin))
	}

	logTee = mode != ""
	if lp := env("QUASAR_LED_LOGFILE", "/data/quasar-bridge/led-painter.log"); lp != "-" {
		if st, err := os.Stat(lp); err == nil && st.Size() > 256<<10 {
			os.Rename(lp, lp+".1")
		}
		logf, _ = os.OpenFile(lp, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0666)
	}
	in, err := openFB(env("QUASAR_LED_FB", "/dev/graphics/fb5"))
	if err != nil {
		logln("fatal: fb: %v", err)
		os.Exit(1)
	}
	out, err := openRing(env("QUASAR_LED_BASE", "/sys/class/leds"), in.n)
	if err != nil {
		logln("fatal: ring: %v", err)
		os.Exit(1)
	}

	if mode == "-status" {
		own := map[string]int{}
		for i := range out.paths {
			own[out.owner(i)]++
		}
		fmt.Printf("узлов %d, триггеры: %v (у Алисы должно быть %s на всех)\n", len(out.paths), own, aliceTrig)
		return
	}
	if !lock(env("QUASAR_LED_LOCK", "/data/quasar-bridge/led-painter.lock")) {
		fmt.Println("кольцом уже управляет другой led-painter — этот не запускаю")
		os.Exit(2)
	}

	p := &painter{
		in:       in,
		out:      out,
		r:        float64(envI("QUASAR_LED_R", 11)),
		g:        float64(envI("QUASAR_LED_G", 218)),
		b:        float64(envI("QUASAR_LED_B", 81)),
		fill:     float64(envI("QUASAR_LED_IDLE_PCT", 0)) / 100,
		fillWait: time.Duration(envI("QUASAR_LED_IDLE_MS", 400)) * time.Millisecond,
		blDir:    env("QUASAR_LED_BACKLIGHT", "/sys/class/backlight/fb5"),
		interval: time.Duration(envI("QUASAR_LED_INTERVAL_MS", 8)) * time.Millisecond,
		wake:     make(chan struct{}, 1),
		done:     make(chan struct{}),
	}

	switch mode {
	case "-restore":
		p.checkOwners("ручной возврат")
		logln("у Алисы %d/%d узлов", len(out.paths)-len(out.foreign()), len(out.paths))
		return
	case "-test":
		n, _ := strconv.Atoi(arg)
		if n <= 0 {
			n = 5
		}
		if p.fill == 0 {
			p.fill = 0.6
		}
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
		go p.run()
		p.set(true, fmt.Sprintf("test %ds", n), 0)
		select {
		case <-time.After(time.Duration(n) * time.Second):
		case <-sig:
		}
		p.stop()
		return
	case "":
	default:
		fmt.Println("режимы: (без аргументов) | -test N | -status | -restore | -replay FILE")
		os.Exit(2)
	}

	maxTurn := time.Duration(envI("QUASAR_LED_MAX_TURN_S", 180)) * time.Second
	maxFollow := time.Duration(envI("QUASAR_LED_MAX_FOLLOW_S", 15)) * time.Second
	linger := time.Duration(envI("QUASAR_LED_LINGER_MS", 400)) * time.Millisecond
	logln("led-painter %s started: fb %dx1 (%d B/px), цвет %v,%v,%v, заливка в тишине %.0f%%",
		version, in.n, in.px, p.r, p.g, p.b, p.fill*100)
	p.checkOwners("старт") // если прошлый экземпляр убили посреди хода

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go p.run()
	lines := make(chan string, 1024)
	go follow(env("QUASAR_LED_LOG", "/data/quasar-bridge/bridge.log"), lines)

	tr := &tracker{followWin: followWin}
	safety := time.NewTicker(time.Second)
	for {
		select {
		case s := <-sig:
			logln("signal %v: возвращаю кольцо и выхожу", s)
			p.stop()
			return
		case <-p.done:
			return
		case <-safety.C:
			if tr.expire(time.Now(), maxTurn, maxFollow) {
				p.set(false, "safety timeout", 0)
			}
		case line := <-lines:
			if on, why, changed, soft := tr.feed(line, time.Now()); changed {
				d := time.Duration(0)
				if soft {
					d = linger
				}
				p.set(on, why, d)
			}
		}
	}
}
