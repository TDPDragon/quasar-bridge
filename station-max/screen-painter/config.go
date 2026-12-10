package main

// Правила экрана: screen.json рядом с конфигом Bridge. Файл пишет панель Bridge,
// screen-painter перечитывает его сам. Нет файла — экран у Яндекса, painter ничего не пишет.
//
//	{"version":1,"source":"yandex"|"mine","level":1..100,
//	 "clock":{"face":"classic","hour24":true,"colon":"blink","seconds":"none","align":"center",
//	          "hide":false,"dx":0,"dy":0},
//	 "screen":"id своего экрана в панели","picture":{"frames":[...]}}   — см. picture.go

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

const (
	rulesVersion = 1
	srcYandex    = "yandex" // экран у Алисы, не пишем
	srcMine      = "mine"   // свои часы
)

type clockFile struct {
	Face    string `json:"face"`
	Hour24  *bool  `json:"hour24"`
	Colon   string `json:"colon"`
	Seconds string `json:"seconds"`
	Align   string `json:"align"`
	Size    string `json:"size,omitempty"` // s | m | l, пусто — родной размер шрифта
	Hide    bool   `json:"hide,omitempty"` // часы спрятаны: на экране только картинка
	DX      int    `json:"dx,omitempty"`   // сдвиг часов в точках: вправо +
	DY      int    `json:"dy,omitempty"`   // вниз +
}

type rulesFile struct {
	Version int          `json:"version"`
	Source  string       `json:"source"`
	Level   int          `json:"level"`
	Clock   clockFile    `json:"clock"`
	Screen  string       `json:"screen"`
	Picture *pictureFile `json:"picture"`
}

type rules struct {
	Source  string
	Level   int // 1..100, множитель яркости пикселей
	Clock   Clock
	Screen  string
	Picture *Picture
}

func defaultRules() rules { return rules{Source: srcYandex, Level: 100, Clock: defaultClock()} }

func pick(field, v string, allowed []string, def string, warn *[]string) string {
	if v == "" {
		return def
	}
	if slices.Contains(allowed, v) {
		return v
	}
	*warn = append(*warn, fmt.Sprintf("%s %q неизвестен — взят %s", field, v, def))
	return def
}

// clock переводит настройки часов из файла в готовые; пустые поля — по умолчанию,
// неизвестные — тоже по умолчанию, с предупреждением.
func (cf clockFile) clock() (Clock, []string) {
	var warn []string
	d := defaultClock()
	c := Clock{
		Face:    pick("циферблат", cf.Face, faceNames, d.Face, &warn),
		Hour24:  cf.Hour24 == nil || *cf.Hour24,
		Colon:   pick("двоеточие", cf.Colon, colonNames, d.Colon, &warn),
		Seconds: pick("секунды", cf.Seconds, secondsNames, d.Seconds, &warn),
		Align:   pick("выравнивание", cf.Align, alignNames, d.Align, &warn),
		Size:    pickSize(cf.Size, &warn),
		Hide:    cf.Hide,
		DX:      shift("dx", cf.DX, screenW-1, &warn),
		DY:      shift("dy", cf.DY, screenH-1, &warn),
	}
	return c, warn
}

func pickSize(v string, warn *[]string) string {
	for _, s := range sizeNames {
		if v == s {
			return v
		}
	}
	*warn = append(*warn, fmt.Sprintf("размер %q неизвестен — взят родной", v))
	return ""
}

// shift ограничивает сдвиг часов: дальше края они целиком уходят с экрана.
func shift(field string, v, limit int, warn *[]string) int {
	if v < -limit || v > limit {
		*warn = append(*warn, fmt.Sprintf("сдвиг %s %d вне ±%d", field, v, limit))
		return max(-limit, min(limit, v))
	}
	return v
}

func fileClock(c Clock) clockFile {
	h := c.Hour24
	return clockFile{Face: c.Face, Hour24: &h, Colon: c.Colon, Seconds: c.Seconds, Align: c.Align, Size: c.Size, Hide: c.Hide, DX: c.DX, DY: c.DY}
}

func normLevel(v int, warn *[]string) int {
	switch {
	case v == 0:
		return 100
	case v < 1 || v > 100:
		*warn = append(*warn, fmt.Sprintf("яркость %d вне 1..100", v))
		return max(1, min(100, v))
	}
	return v
}

// parseRules разбирает screen.json. Ошибка — файл не применять вовсе; предупреждения —
// файл применён, но часть полей взята по умолчанию.
func parseRules(raw []byte) (rules, []string, error) {
	var f rulesFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return defaultRules(), nil, err
	}
	if f.Version != rulesVersion {
		return defaultRules(), nil, fmt.Errorf("правила версии %d, нужна %d", f.Version, rulesVersion)
	}
	var warn []string
	r := rules{Source: pick("источник", f.Source, []string{srcYandex, srcMine}, srcYandex, &warn)}
	r.Level = normLevel(f.Level, &warn)
	c, w := f.Clock.clock()
	r.Clock, warn = c, append(warn, w...)
	r.Screen = f.Screen
	pic, err := f.Picture.picture()
	if err != nil {
		warn = append(warn, err.Error()+" — экран без картинки")
	}
	r.Picture = pic
	return r, warn, nil
}

// loadRules читает файл правил. Нет файла — по умолчанию (экран у Яндекса), это не ошибка.
func loadRules(path string) (rules, []string, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return defaultRules(), nil, nil
	}
	if err != nil {
		return defaultRules(), nil, err
	}
	return parseRules(raw)
}

// parseClockStrict — настройки часов из командной строки (-render-json): тут всё строго,
// неизвестное значение — ошибка, а не подмена.
func parseClockStrict(raw string) (Clock, error) {
	var cf clockFile
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cf); err != nil {
		return Clock{}, fmt.Errorf("настройки часов: %v", err)
	}
	c, warn := cf.clock()
	if len(warn) > 0 {
		return Clock{}, errors.New(strings.Join(warn, "; "))
	}
	return c, nil
}
