// led-painter v6: подсветка кольца Станции Макс по правилам «сцена → вид».
//
// Как устроено кольцо (проверено 2026-12-08, в т.ч. по дизассемблеру quasar_led_ring.ko):
//   - 24 сегмента RGB = 72 LED-узла /sys/class/leds/station2:{red,green,blue}:ringN.
//   - Алиса (com.yandex.io.sdk) рисует кадры в framebuffer /dev/graphics/fb5 (24x1, B,G,R).
//     Модуль quasar_led_ring на каждый pan (и на каждый close fb5) выводит ТЕКУЩИЙ кадр
//     на все узлы, у которых стоит триггер led_ring_fb, с поправкой на яркость
//     /sys/class/backlight/fb5. Узлы без триггера он пропускает.
//   - Запись в brightness узла идёт на чип напрямую.
//   - ГЛАВНАЯ ЛОВУШКА: запись «0» в brightness сама снимает с узла триггер (так устроен
//     led-class в ядре). Поэтому писать в узлы можно только после захвата, а после —
//     обязательно вернуть триггер.
//
// Что делает v6:
//   - Сцену (тишина, Алиса рисует, нейросеть думает / отвечает / слушает продолжение) определяет
//     по bridge.log (turns.go) и по кадрам Алисы в fb5.
//   - Как выглядит каждая сцена, берёт из led.json (config.go). Вид складывается из цвета (один
//     или градиент, по кругу или во времени), формы (всё кольцо, огоньки, дуги, анимация Алисы)
//     и движения (вращение, дыхание, мерцание). Файл пишет панель Bridge, painter перечитывает
//     его на лету. Без файла ведёт себя как v4: ход нейросети малахитовый, остальное у Алисы.
//   - Пока сцена отдана Алисе, в кольцо не пишет. Если и тишина, и «Алиса рисует» отданы Алисе
//     и вспышек нет — не опрашивает даже fb (как v4).
//   - Чтобы показать свой вид, ЗАХВАТЫВАЕТ кольцо (снимает триггер со всех 72 узлов), потом
//     ВОЗВРАЩАЕТ: ставит led_ring_fb и «пинает» fb5 (open+close → модуль выводит кадр Алисы).
//     После договорённого ответа отпускает с задержкой 0,4 с: колонка через ~0,1 с сама начинает
//     слушать продолжение, и кольцо не мигает на стыке.
//   - Между видами переходит плавно, в том числе от кадра Алисы при захвате.
//   - v7: сцена screen_clock — пока на экране свои часы Bridge (screen_live_state в bridge.log),
//     SDK крутит на кольце анимацию «говорит»; по умолчанию кольцо в этой сцене тёмное.
//   - Разовые события (ошибка нейросети, вызов инструмента, старт музыки, шёпот, запуск Bridge)
//     показывает коротким эффектом поверх сцены: вспышка, проход по кругу, волна.
//   - При выходе (SIGTERM/SIGINT/SIGHUP, паника) кольцо возвращается. Если процесс убит
//     насмерть (kill -9), триггеры вернёт watchdog.sh или следующий запуск.
//
// Режимы:  led-painter            демон (следит за bridge.log)
//
//	led-painter -test 5    захватить кольцо на 5 с (ровный цвет нейросети) и вернуть
//	led-painter -status    показать, чьи сейчас узлы
//	led-painter -restore   вернуть все узлы Алисе
//	led-painter -replay F  прогнать лог F через разбор сцен (кольцо не трогает)
package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	version   = "v7"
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
	logMu    sync.Mutex
	logf     *os.File
	logPath  string
	logBytes int64
	logTee   bool // дублировать в stdout (ручные режимы)
)

const logLimit = 256 << 10

func openLog(path string) {
	logPath = path
	if st, err := os.Stat(path); err == nil {
		logBytes = st.Size()
	}
	if logBytes > logLimit {
		os.Rename(path, path+".1")
		logBytes = 0
	}
	logf, _ = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0666)
}

func logln(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	line := time.Now().Format("2006-01-02 15:04:05.000 ") + msg + "\n"
	logMu.Lock()
	defer logMu.Unlock()
	if logf != nil {
		logf.WriteString(line)
		// painter живёт неделями: журнал подрезаем на ходу, а не только при старте.
		if logBytes += int64(len(line)); logBytes > logLimit {
			logf.Close()
			logf = nil
			openLog(logPath)
		}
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

// sceneState — что показывать сейчас. Пока не наступил hold, действует прежний план prev:
// так сцена отпускается с задержкой.
type sceneState struct {
	pl, prev *plan
	hold     time.Time
}

// showReq — предпросмотр из панели: вид поверх любой сцены до момента until.
type showReq struct {
	lk    *look
	until time.Time
}

type painter struct {
	in       *fbIn
	out      *ring
	blDir    string        // /sys/class/backlight/fb5: общая яркость кольца, как у Алисы
	interval time.Duration // шаг, когда зеркалим анимацию Алисы

	state atomic.Pointer[sceneState]
	fx    atomic.Pointer[fx]
	show  atomic.Pointer[showReq]
	fade  atomic.Int64 // плавный переход между видами, мс
	quit  atomic.Bool
	wake  chan struct{}
	done  chan struct{}
}

const (
	aliceGap = 600 * time.Millisecond // сколько тёмных кадров подряд считаем паузой внутри анимации Алисы
	pollStep = 20 * time.Millisecond  // опрос fb, когда ждём Алису или держим ровный цвет
	animStep = 33 * time.Millisecond  // движение и плавные переходы
	fxStep   = 15 * time.Millisecond
)

func (p *painter) kick() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// setPlan сообщает циклу новую сцену. linger > 0: прежний вид держится ещё linger,
// если за это время не придёт новая сцена.
func (p *painter) setPlan(pl *plan, linger time.Duration) {
	st := &sceneState{pl: pl}
	if old := p.state.Load(); old != nil && linger > 0 {
		st.prev, st.hold = old.pl, time.Now().Add(linger)
	}
	p.state.Store(st)
	p.kick()
}

func (p *painter) startFX(f *fx) {
	f.start = time.Now()
	p.fx.Store(f)
	p.kick()
}

func (p *painter) preview(lk *look, d time.Duration) {
	if lk == nil {
		p.show.Store(nil)
	} else {
		p.show.Store(&showReq{lk: lk, until: time.Now().Add(d)})
	}
	p.kick()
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
	cur, out, shown, fadeFrom := make([]byte, size), make([]byte, size), make([]byte, size), make([]byte, size)
	captured := false
	var (
		since, scaleAt, aliceAt, fadeAt time.Time
		born                            = time.Now() // общий отсчёт анимаций: смена вида не сбивает фазу
		healAt                          = born
		frames                          int
		scale                           = 1.0
		alice, leaving                  bool
		curLook                         *look
	)
	dim := func(dst, src []byte) { // кадр Алисы с её же яркостью: то, что сейчас видно на кольце
		for i, v := range src {
			dst[i] = byte(float64(v)*scale + 0.5)
		}
	}
	release := func() {
		if !captured {
			return
		}
		captured, curLook, leaving = false, nil, false
		failed := p.out.giveBack(p.in, nil)
		left := len(p.out.foreign())
		logln("кольцо возвращено Алисе: держали %.1fs, кадров %d, ошибок записи %d, не у Алисы %d/%d",
			time.Since(since).Seconds(), frames, failed, left, len(p.out.trg))
		if left > 0 {
			p.checkOwners("после возврата")
		}
		healAt = time.Now()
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
	pause := func(d time.Duration) {
		select {
		case <-p.wake:
		case <-time.After(d):
		}
	}
	for {
		if p.quit.Load() {
			release()
			return
		}
		now := time.Now()
		var pl *plan
		if st := p.state.Load(); st != nil {
			if pl = st.pl; now.Before(st.hold) {
				pl = st.prev
			}
		}
		fl := p.fx.Load()
		if fl != nil && now.Sub(fl.start) >= fl.total() {
			p.fx.CompareAndSwap(fl, nil)
			fl = nil
		}
		sh := p.show.Load()
		if sh != nil && !now.Before(sh.until) {
			p.show.CompareAndSwap(sh, nil)
			sh = nil
		}
		// Всё у Алисы и кольцо уже у неё: не пишем и не опрашиваем, спим до следующего события.
		asleep := pl.empty() && fl == nil && sh == nil
		if asleep && !captured {
			alice = false
			select {
			case <-p.wake:
			case <-heal.C:
				p.checkOwners("проверка в простое")
			}
			continue
		}

		p.in.read(cur)
		if !allZero(cur) {
			alice, aliceAt = true, now
		} else if alice && now.Sub(aliceAt) > aliceGap {
			alice = false
		}
		var lk *look
		switch {
		case sh != nil:
			lk = sh.lk
		case pl.empty():
		case alice:
			lk = pl.alice
		default:
			lk = pl.quiet
		}
		fade := time.Duration(p.fade.Load()) * time.Millisecond
		if lk == nil && fl == nil {
			// Очередь Алисы. Сначала плавно уходим к её кадру, потом отдаём кольцо.
			if captured && fade > 0 {
				if !leaving {
					leaving, curLook, fadeAt = true, nil, now
					copy(fadeFrom, shown)
				}
				if k := float64(now.Sub(fadeAt)) / float64(fade); k < 1 {
					dim(out, cur)
					for i := range out {
						out[i] = byte(float64(fadeFrom[i]) + (float64(out[i])-float64(fadeFrom[i]))*k + 0.5)
					}
					if !bytes.Equal(out, shown) {
						p.out.paint(out)
						copy(shown, out)
						frames++
					}
					pause(animStep)
					continue
				}
			}
			release()
			if asleep {
				continue
			}
			// Следим за fb: как только Алиса замолчит или заговорит, вид может смениться.
			if now.Sub(healAt) > 60*time.Second {
				p.checkOwners("проверка в простое")
				healAt = now
			}
			pause(pollStep)
			continue
		}
		leaving = false

		if now.Sub(scaleAt) > 500*time.Millisecond {
			scale, scaleAt = p.scale(), now
		}
		step := pollStep
		if lk != nil {
			if lk != curLook {
				if captured {
					copy(fadeFrom, shown) // плавно уходим от прежнего вида
					fadeAt = now
				}
				curLook = lk
			}
			lk.render(cur, out, now.Sub(born), scale)
			switch {
			case lk.shape == shAlice && !lk.dark:
				step = p.interval
			case lk.animated():
				step = animStep
			}
		} else {
			// Сцена у Алисы, но идёт эффект события: под ним остаётся её кадр.
			curLook = nil
			dim(out, cur)
			step = p.interval
		}
		if !captured {
			dim(fadeFrom, cur) // входим плавно от того, что рисует Алиса
			fadeAt = now
		}
		if fade > 0 && now.Sub(fadeAt) < fade {
			k := float64(now.Sub(fadeAt)) / float64(fade)
			for i := range out {
				out[i] = byte(float64(fadeFrom[i]) + (float64(out[i])-float64(fadeFrom[i]))*k + 0.5)
			}
			step = min(step, animStep)
		}
		if fl != nil {
			fl.apply(out, now.Sub(fl.start), scale)
			step = fxStep
		}
		if !captured {
			if failed := p.out.capture(out); failed > 0 {
				logln("захват: %d узлов не отдали триггер", failed)
			}
			captured, since, frames = true, now, 1
			copy(shown, out)
		} else if !bytes.Equal(out, shown) {
			p.out.paint(out)
			copy(shown, out)
			frames++
		}
		pause(step)
	}
}

// stop возвращает кольцо и ждёт завершения цикла.
func (p *painter) stop() {
	p.quit.Store(true)
	p.kick()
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
		if u := tr.feed(line, time.Now()); u.changed || u.event != "" {
			ts := ""
			if i := strings.Index(line, `"time":"`); i >= 0 && len(line) > i+31 {
				ts = line[i+19 : i+31]
			}
			if u.changed {
				fmt.Printf("%s scene %-13s %s\n", ts, tr.scene(), u.why)
			}
			if u.event != "" {
				fmt.Printf("%s event %-13s %s\n", ts, u.event, u.why)
			}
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

// daemon — всё, что нужно главному циклу: правила, разбор лога и painter.
type daemon struct {
	p          *painter
	tr         *tracker
	cfg        ledConfig
	cfgPath    string
	cfgStamp   string // размер и время файла правил, по которым он загружен
	cfgErr     string
	statusPath string
}

func stamp(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return "-"
	}
	return fmt.Sprintf("%d/%d", st.Size(), st.ModTime().UnixNano())
}

// reload перечитывает правила, если файл изменился. Битый файл не применяет: остаются прежние.
func (d *daemon) reload(force bool) bool {
	s := stamp(d.cfgPath)
	if !force && s == d.cfgStamp {
		return false
	}
	d.cfgStamp = s
	cfg, err := loadConfig(d.cfgPath)
	if err != nil {
		d.cfgErr = err.Error()
		logln("правила %s не прочитаны: %v — работаю по прежним", d.cfgPath, err)
		return true
	}
	d.cfg, d.cfgErr = cfg, ""
	flashes := 0
	for _, e := range cfg.Events {
		if e.On {
			flashes++
		}
	}
	d.p.fade.Store(int64(cfg.FadeMS))
	logln("правила загружены (%s): включено %v, яркость %d%%, сцены %v, события %d, цвета по правилам %d",
		d.cfgPath, cfg.Enabled, cfg.Brightness, sceneSummary(cfg), flashes, len(cfg.Personas))
	return true
}

func sceneSummary(c ledConfig) string {
	var out []string
	for _, name := range []string{scIdle, scAlice, scThinking, scSpeaking, scFollow, scScreen} {
		s := c.Scenes[name]
		if s.Owner == ownMine {
			out = append(out, name+"=mine/"+s.Shape)
		} else {
			out = append(out, name+"="+s.Owner)
		}
	}
	return strings.Join(out, " ")
}

// apply отдаёт painter вид текущей сцены и записывает состояние для панели.
func (d *daemon) apply(why string, linger time.Duration) {
	scene := d.tr.scene()
	d.p.setPlan(d.cfg.plan(scene, d.tr.rule), linger)
	logln("сцена %s (%s)", scene, why)
	d.writeStatus()
}

func (d *daemon) writeStatus() {
	if d.statusPath == "" {
		return
	}
	raw, _ := json.Marshal(map[string]any{
		"version": version, "pid": os.Getpid(), "scene": d.tr.scene(), "rule": d.tr.rule,
		"enabled": d.cfg.Enabled, "config_error": d.cfgErr, "updated": time.Now().UTC().Format(time.RFC3339),
	})
	tmp := d.statusPath + ".tmp"
	if os.WriteFile(tmp, raw, 0644) == nil {
		os.Rename(tmp, d.statusPath)
	}
}

// showPreview выполняет просьбу панели «показать на кольце». Яркость, гамма и подгонка берутся
// из просьбы: панель показывает правки, которые ещё не сохранены.
func (d *daemon) showPreview(pv *preview) {
	c := d.cfg
	c.Gamma, c.Mirror, c.Offset = pv.Gamma, pv.Mirror, clampInt(pv.Offset, 0, 23, 0)
	c.Brightness = clampInt(pv.Brightness, 1, 100, c.Brightness)
	switch {
	case pv.Stop:
		d.p.preview(nil, 0)
	case pv.Event != nil:
		logln("предпросмотр: событие %s %s", pv.Event.Effect, pv.Event.Color)
		d.p.startFX(c.makeFX(*pv.Event))
	default:
		lk := c.sceneLook(*pv.Scene, nil)
		logln("предпросмотр: вид %s/%s на %d с", pv.Scene.Owner, pv.Scene.Shape, pv.Seconds)
		if lk != nil {
			lk.demo = true // Алиса сейчас может молчать — её анимацию показываем условно
		}
		d.p.preview(lk, time.Duration(pv.Seconds)*time.Second)
	}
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
		openLog(lp)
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
		blDir:    env("QUASAR_LED_BACKLIGHT", "/sys/class/backlight/fb5"),
		interval: time.Duration(envI("QUASAR_LED_INTERVAL_MS", 8)) * time.Millisecond,
		wake:     make(chan struct{}, 1),
		done:     make(chan struct{}),
	}
	d := &daemon{
		p:          p,
		tr:         &tracker{followWin: followWin},
		cfgPath:    env("QUASAR_LED_CONFIG", "/data/quasar-bridge/led.json"),
		statusPath: env("QUASAR_LED_STATUS", "/data/quasar-bridge/led-status.json"),
	}
	previewPath := env("QUASAR_LED_PREVIEW", "/data/quasar-bridge/led-preview.json")

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)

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
		d.cfg = defaultConfig()
		sc := d.cfg.Scenes[scSpeaking]
		sc.Shape, sc.Level = shFull, 60
		go p.run()
		logln("test %ds", n)
		p.preview(d.cfg.sceneLook(sc, nil), time.Duration(n)*time.Second)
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
	logln("led-painter %s started: fb %dx1 (%d B/px)", version, in.n, in.px)
	p.checkOwners("старт") // если прошлый экземпляр убили посреди хода
	os.Remove(previewPath)
	d.cfg = defaultConfig()
	d.reload(true)

	go p.run()
	d.apply("старт", 0)
	lines := make(chan string, 1024)
	go follow(env("QUASAR_LED_LOG", "/data/quasar-bridge/bridge.log"), lines)

	tick := time.NewTicker(100 * time.Millisecond)
	safety := time.NewTicker(time.Second)
	for {
		select {
		case s := <-sig:
			logln("signal %v: возвращаю кольцо и выхожу", s)
			p.stop()
			os.Remove(d.statusPath)
			return
		case <-p.done:
			return
		case <-safety.C:
			if d.tr.expire(time.Now(), maxTurn, maxFollow) {
				d.apply("safety timeout", 0)
			}
		case <-tick.C:
			if d.reload(false) {
				d.apply("правила изменились", 0)
			}
			if pv := takePreview(previewPath); pv != nil {
				d.showPreview(pv)
			}
		case line := <-lines:
			u := d.tr.feed(line, time.Now())
			if u.changed {
				hold := time.Duration(0)
				if u.soft {
					hold = linger
				}
				d.apply(u.why, hold)
			}
			if u.event != "" {
				if f := d.cfg.eventFX(u.event); f != nil {
					logln("событие %s: %s (%s)", u.event, f.kind, u.why)
					p.startFX(f)
				}
			}
		}
	}
}
