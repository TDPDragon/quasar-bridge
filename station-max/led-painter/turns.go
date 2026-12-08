package main

// Разбор bridge.log: когда ход у нейросети (кольцо красим), а когда у Алисы (не трогаем).
//
// Как выглядит ход ChatGPT в логе Quasar Bridge (проверено на живых логах 2026-12-08):
//
//	native_request_shape  event_type=voice_input   колонка начала слушать фразу
//	native_route_decision route=llm                ты договорил, Bridge отдал фразу нейросети  → КРАСИМ
//	native_progress_started / native_tts_ready     «секунду…», ответ озвучивается
//	native_playback_status finished_reported=true  ответ договорён                             → ОТДАЁМ
//	native_request_shape  (через ~0,1 с)           колонка сама слушает продолжение            → КРАСИМ
//	  ├─ native_route_decision route=llm           продолжение ушло нейросети                  → красим дальше
//	  ├─ native_route_decision route=yandex        продолжение ушло Алисе                      → ОТДАЁМ
//	  └─ native_playback_status (тишина, ~5 с)     ничего не сказали                           → ОТДАЁМ
//
// Если ответ перебили («Алиса, стоп»), native_playback_status приходит с finished_reported=false:
// тогда новая фраза — обычная, зелёным её не красим.

import (
	"encoding/json"
	"strings"
	"time"
)

const (
	stIdle   = iota // ход Алисы или тишина: кольцо не трогаем
	stFollow        // колонка слушает продолжение после ответа нейросети
	stLLM           // Bridge отдал фразу нейросети, идёт ответ
)

type entry struct {
	Time             string `json:"time"`
	Msg              string `json:"msg"`
	Request          string `json:"request"`
	Route            string `json:"route"`
	Rule             string `json:"rule"`
	Source           string `json:"source"`
	EventType        string `json:"event_type"`
	FinishedReported bool   `json:"finished_reported"`
}

type tracker struct {
	followWin time.Duration // сколько после конца ответа ждём, что колонка сама начнёт слушать
	cur       string        // текущий запрос (первые 8 символов id)
	state     int
	llmEnd    time.Time // когда нейросеть договорила (время из лога)
	since     time.Time // когда state сменился (настенные часы, для предохранителя)
}

func (t *tracker) to(state int, now time.Time) {
	if t.state != state {
		t.state = state
		t.since = now
	}
}

// feed разбирает строку лога. changed=true, если состояние хода сменилось; on — красить ли кольцо.
// soft=true: нейросеть договорила, и колонка, скорее всего, тут же начнёт слушать продолжение —
// кольцо стоит отпускать с небольшой задержкой, чтобы оно не мигнуло фиолетовым на стыке.
func (t *tracker) feed(line string, now time.Time) (on bool, why string, changed, soft bool) {
	if !strings.Contains(line, `"msg":"native_`) {
		return
	}
	var e entry
	if json.Unmarshal([]byte(line), &e) != nil {
		return
	}
	ts, err := time.Parse(time.RFC3339Nano, e.Time)
	if err != nil {
		ts = now
	}
	req := e.Request
	if len(req) > 8 {
		req = req[:8]
	}
	was := t.state
	switch e.Msg {
	case "native_request_shape":
		if e.EventType != "" && e.EventType != "voice_input" {
			return
		}
		t.cur = req
		follow := !t.llmEnd.IsZero() && !ts.Before(t.llmEnd) && ts.Sub(t.llmEnd) < t.followWin
		t.llmEnd = time.Time{}
		if follow {
			t.to(stFollow, now)
			return true, "follow-up listen " + req, was != stFollow, false
		}
		if was != stIdle {
			t.to(stIdle, now)
			return false, "new phrase " + req, true, false
		}
	case "native_route_decision":
		if t.cur != "" && req != t.cur {
			return
		}
		t.cur = req
		if e.Route == "llm" {
			t.to(stLLM, now)
			return true, "route llm " + req + " (" + e.Rule + "/" + e.Source + ")", was != stLLM, false
		}
		if was != stIdle {
			t.to(stIdle, now)
			return false, "route " + e.Route + " " + req, true, false
		}
	case "native_playback_status":
		if req != t.cur || was == stIdle {
			return
		}
		why = "follow-up ended " + req
		if was == stLLM {
			why = "answer interrupted " + req
			if e.FinishedReported {
				t.llmEnd = ts
				why = "answer finished " + req
				soft = true
			}
		}
		t.to(stIdle, now)
		return false, why, true, soft
	}
	return
}

// expire — предохранитель: если конец хода в логе так и не появился, отпускаем кольцо.
func (t *tracker) expire(now time.Time, maxTurn, maxFollow time.Duration) bool {
	lim := maxTurn
	switch t.state {
	case stIdle:
		return false
	case stFollow:
		lim = maxFollow
	}
	if now.Sub(t.since) <= lim {
		return false
	}
	t.llmEnd = time.Time{}
	t.to(stIdle, now)
	return true
}
