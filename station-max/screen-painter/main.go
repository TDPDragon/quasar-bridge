// screen-painter: рендер экрана 25x16 Станции Макс.
//
// На экран колонки painter сам не пишет (2026-12-10): запись в fb4 мерцала, потому что
// SDK колонки тоже рисует на экране. Теперь Bridge собирает экран в GIF этой программой
// и отдаёт его колонке через draw_led_screen, а колонка рисует его сама.
//
// Экран = картинка (кадры 25x16 серого, picture в screen.json) + часы поверх со сдвигом,
// горит то, что ярче; яркость level (1..100) — масштаб пикселей. Правила — config.go.
//
// Режимы:
//
//	screen-painter -render FACE HH:MM[:SS] [key=value ...]   кадр ASCII-рисунком (FACE all — все)
//	screen-painter -render-json '{"face":..}' [-at RFC3339] [-level N]   секунда часов в JSON для панели
//	screen-painter -render-gif -rules screen.json -at T -until T -out file.gif   экран на отрезок (gif.go)
//	screen-painter -blank-gif -out file.gif   чёрный кадр без повтора: экран обратно Яндексу
//	screen-painter -version
//
// Ошибки — код 2 и текст в stderr. Пишет только файл -out.
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const version = "v2"

const animStep = 100 * time.Millisecond // шаг кадров -render-json

const usage = "режимы: -render FACE HH:MM | -render-json JSON [-at T] [-level N] | -render-gif -rules F -at T -until T -out F | -blank-gif -out F | -version"

func onAndroid() bool {
	if os.Getenv("ANDROID_ROOT") != "" {
		return true
	}
	_, err := os.Stat("/system/build.prop")
	return err == nil
}

// clockZone: TZ из окружения, иначе time.Local. На Android zoneinfo для Go нет и Local
// оказывается UTC — тогда Москва (+03:00, колонка стоит там).
func clockZone() *time.Location {
	if tz := strings.TrimPrefix(os.Getenv("TZ"), ":"); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	if _, off := time.Now().In(time.Local).Zone(); off == 0 && onAndroid() {
		return time.FixedZone("MSK", 3*3600)
	}
	return time.Local
}

func scalePix(v uint8, level int) uint8 {
	if v == 0 {
		return 0
	}
	return uint8(max(1, (int(v)*level+50)/100))
}

// ---------- ручные режимы ----------

// renderCLI: -render FACE HH:MM[:SS] [face=.. hour24=false colon=.. seconds=.. align=..]
func renderCLI(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "использование: -render FACE|all HH:MM[:SS] [hour24=false colon=off seconds=bar align=left size=s|m|l]")
		return 2
	}
	var h, m, s int
	if n, _ := fmt.Sscanf(args[1], "%d:%d:%d", &h, &m, &s); n < 2 || h > 23 || m > 59 || s > 59 || h < 0 || m < 0 || s < 0 {
		fmt.Fprintf(os.Stderr, "время %q: нужно HH:MM или HH:MM:SS\n", args[1])
		return 2
	}
	cf := fileClock(defaultClock())
	for _, kv := range args[2:] {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "hour24":
			b := v != "false" && v != "0"
			cf.Hour24 = &b
		case "colon":
			cf.Colon = v
		case "seconds":
			cf.Seconds = v
		case "align":
			cf.Align = v
		case "size":
			cf.Size = v
		default:
			fmt.Fprintf(os.Stderr, "неизвестный параметр %q\n", kv)
			return 2
		}
	}
	faces := []string{args[0]}
	if args[0] == "all" {
		faces = faceNames
	}
	t := time.Date(2026, 1, 1, h, m, s, 0, time.UTC)
	for _, face := range faces {
		cf.Face = face
		raw, _ := json.Marshal(cf)
		clk, err := parseClockStrict(string(raw))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		fmt.Printf("%s %s\n%s", face, args[1], asciiFrame(Render(clk, t)))
	}
	return 0
}

type jsonFrame struct {
	MS int    `json:"ms"`
	Px string `json:"px"`
}

// renderJSON — секунда анимации часов для панели: кадры по 100 мс, одинаковые подряд склеены.
// Только часы, без сдвига и без картинки: их панель накладывает сама, как Compose.
// Без файлов и fb4: Bridge вызывает это на каждый предпросмотр.
func renderJSON(clk Clock, t time.Time, lvl int) ([]byte, error) {
	start := t.Truncate(time.Second)
	var frames []jsonFrame
	var last []byte
	for i := 0; i < 10; i++ {
		fr := Render(clk, start.Add(time.Duration(i)*animStep))
		px := make([]byte, 0, screenW*screenH)
		for y := range fr {
			for _, v := range fr[y] {
				px = append(px, scalePix(v, lvl))
			}
		}
		if last != nil && bytes.Equal(px, last) {
			frames[len(frames)-1].MS += int(animStep / time.Millisecond)
			continue
		}
		last = px
		frames = append(frames, jsonFrame{MS: int(animStep / time.Millisecond), Px: base64.StdEncoding.EncodeToString(px)})
	}
	return json.Marshal(map[string]any{"w": screenW, "h": screenH, "frames": frames})
}

// renderJSONCLI: -render-json '{...}' [-at RFC3339] [-level N]
func renderJSONCLI(args []string) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(os.Stderr, format+"\n", a...)
		return 2
	}
	if len(args) < 1 {
		return fail("использование: -render-json '{\"face\":\"dots\",...}' [-at 2026-12-10T12:34:56+03:00] [-level 1..100]")
	}
	clk, err := parseClockStrict(args[0])
	if err != nil {
		return fail("%v", err)
	}
	t, lvl := time.Now().In(clockZone()), 100
	for i := 1; i < len(args); i += 2 {
		if i+1 >= len(args) {
			return fail("у %s нет значения", args[i])
		}
		switch args[i] {
		case "-at":
			if t, err = time.Parse(time.RFC3339Nano, args[i+1]); err != nil {
				return fail("-at: %v", err)
			}
		case "-level":
			if lvl, err = strconv.Atoi(args[i+1]); err != nil || lvl < 1 || lvl > 100 {
				return fail("-level: нужно 1..100")
			}
		default:
			return fail("неизвестный параметр %s", args[i])
		}
	}
	out, err := renderJSON(clk, t, lvl)
	if err != nil {
		return fail("%v", err)
	}
	os.Stdout.Write(append(out, '\n'))
	return 0
}

func main() {
	mode := ""
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	switch mode {
	case "-render":
		os.Exit(renderCLI(os.Args[2:]))
	case "-render-json":
		os.Exit(renderJSONCLI(os.Args[2:]))
	case "-render-gif":
		os.Exit(renderGIFCLI(os.Args[2:]))
	case "-blank-gif":
		os.Exit(blankGIFCLI(os.Args[2:]))
	case "-version":
		fmt.Println("screen-painter", version)
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
}
