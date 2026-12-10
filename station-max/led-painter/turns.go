package main

// Разбор bridge.log: какая сейчас сцена и какие разовые события случились.
//
// Как выглядит ход нейросети в логе Quasar Bridge (проверено на живых логах 2026-12-08/09):
//
//	native_request_shape  event_type=voice_input   колонка начала слушать фразу
//	native_route_decision route=llm                ты договорил, Bridge отдал фразу нейросети  → ДУМАЕТ
//	native_progress_started / native_tts_ready     через 2 с звучит «секунду…» (это не ответ)
//	native_route          route=llm                нейросеть ответила, ответ пошёл в озвучку   → ОТВЕЧАЕТ
//	native_playback_status finished_reported=true  ответ договорён                             → ТИШИНА
//	native_request_shape  (через ~0,1 с)           колонка сама слушает продолжение            → ПРОДОЛЖЕНИЕ
//	  ├─ native_route_decision route=llm           продолжение ушло нейросети                  → ДУМАЕТ
//	  ├─ native_route_decision route=yandex        продолжение ушло Алисе                      → ТИШИНА
//	  └─ native_playback_status (тишина, ~5 с)     ничего не сказали                           → ТИШИНА
//
// Если ответ перебили («Алиса, стоп»), native_playback_status приходит с finished_reported=false:
// тогда новая фраза — обычная, сцены «продолжение» нет.
//
// Ответ самой Алисы по логу не отследить (native_playback_status для неё приходит сразу),
// поэтому «Алиса рисует» painter определяет сам — по кадрам в fb5.
//
// Разовые события (вспышки):
//
//	native_llm_failed                нейросеть не ответила            → llm_error
//	assistant_tool phase=model       нейросеть вызвала инструмент     → tool_call
//	native_audio_play_seen           Алиса запустила музыку           → music_start
//	native_tts_whisper_activated     ответ шёпотом                    → whisper
//	quasar-bridge starting           Bridge запустился                → bridge_start

import (
	"encoding/json"
	"strings"
	"time"
)

const (
	stIdle     = iota // ход Алисы или тишина
	stFollow          // колонка слушает продолжение после ответа нейросети
	stThinking        // Bridge отдал фразу нейросети, ответа ещё нет
	stSpeaking        // нейросеть отвечает
)

// Разовые события.
const (
	evLLMError    = "llm_error"
	evToolCall    = "tool_call"
	evMusicStart  = "music_start"
	evWhisper     = "whisper"
	evBridgeStart = "bridge_start"
)

type entry struct {
	Time             string `json:"time"`
	Msg              string `json:"msg"`
	Request          string `json:"request"`
	Route            string `json:"route"`
	Rule             string `json:"rule"`
	Source           string `json:"source"`
	EventType        string `json:"event_type"`
	Phase            string `json:"phase"`
	Tool             string `json:"tool"`
	FinishedReported bool   `json:"finished_reported"`
	On               bool   `json:"on"`
}

type tracker struct {
	followWin time.Duration // сколько после конца ответа ждём, что колонка сама начнёт слушать
	cur       string        // текущий запрос (первые 8 символов id)
	rule      string        // правило маршрутизации текущего хода нейросети
	state     int
	llmEnd    time.Time // когда нейросеть договорила (время из лога)
	since     time.Time // когда state сменился (настенные часы, для предохранителя)
	whisper   string    // запрос, для которого вспышка «шёпот» уже была
	screen    bool      // на экране свои часы Bridge (screen_live_state on=true)
}

// update — что изменилось после строки лога.
type update struct {
	changed bool   // сцена сменилась
	why     string // для журнала
	soft    bool   // нейросеть договорила: сцену стоит отпускать с задержкой (см. feed)
	event   string // разовое событие или ""
}

func (t *tracker) scene() string {
	switch t.state {
	case stFollow:
		return scFollow
	case stThinking:
		return scThinking
	case stSpeaking:
		return scSpeaking
	}
	if t.screen {
		return scScreen
	}
	return scIdle
}

func (t *tracker) to(state int, now time.Time) bool {
	if t.state == state {
		return false
	}
	t.state = state
	t.since = now
	return true
}

func interesting(line string) bool {
	return strings.Contains(line, `"msg":"native_`) || strings.Contains(line, `"msg":"assistant_tool"`) ||
		strings.Contains(line, `"msg":"quasar-bridge starting"`) || strings.Contains(line, `"msg":"screen_live_state"`)
}

// feed разбирает строку лога. soft=true: нейросеть договорила, и колонка, скорее всего, тут же
// начнёт слушать продолжение — сцену стоит отпускать с небольшой задержкой, чтобы кольцо
// не мигнуло цветами Алисы на стыке.
func (t *tracker) feed(line string, now time.Time) (u update) {
	if !interesting(line) {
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
	case "screen_live_state":
		if t.screen != e.On {
			t.screen = e.On
			u.changed = t.state == stIdle
		}
		u.why = "screen clock off"
		if e.On {
			u.why = "screen clock on"
		}
		return
	case "native_request_shape":
		if e.EventType != "" && e.EventType != "voice_input" {
			return
		}
		// Новая фраза прерывает картинку Bridge на экране, кольцо снова у Алисы.
		screenWas := t.screen
		t.screen = false
		defer func() { u.changed = u.changed || screenWas }()
		t.cur = req
		follow := !t.llmEnd.IsZero() && !ts.Before(t.llmEnd) && ts.Sub(t.llmEnd) < t.followWin
		t.llmEnd = time.Time{}
		if follow {
			u.changed, u.why = t.to(stFollow, now), "follow-up listen "+req
			return
		}
		t.rule = ""
		u.changed, u.why = t.to(stIdle, now), "new phrase "+req
	case "native_route_decision":
		if t.cur != "" && req != t.cur {
			return
		}
		t.cur = req
		if e.Route == "llm" {
			t.rule = e.Rule
			u.changed, u.why = t.to(stThinking, now), "route llm "+req+" ("+e.Rule+"/"+e.Source+")"
			return
		}
		t.rule = ""
		u.changed, u.why = t.to(stIdle, now), "route "+e.Route+" "+req
	case "native_route":
		// Ответ готов и пошёл в озвучку. Для route=yandex строка означает другое — пропускаем.
		if req == t.cur && was == stThinking && e.Route != "yandex" {
			u.changed, u.why = t.to(stSpeaking, now), "answer ready "+req
		}
	case "native_playback_status":
		if req != t.cur || was == stIdle {
			return
		}
		u.why = "follow-up ended " + req
		if was == stThinking || was == stSpeaking {
			u.why = "answer interrupted " + req
			if e.FinishedReported {
				t.llmEnd = ts
				u.why = "answer finished " + req
				u.soft = true
			}
		}
		u.changed = t.to(stIdle, now)
	case "native_llm_failed":
		u.event, u.why = evLLMError, "llm failed "+req
	case "assistant_tool":
		// phase=context — служебный вызов перед каждым ответом, он не в счёт.
		if e.Phase == "model" {
			u.event, u.why = evToolCall, "tool call "+e.Tool
		}
	case "native_audio_play_seen":
		u.event, u.why = evMusicStart, "music start"
	case "native_tts_whisper_activated":
		if req != t.whisper { // на один ответ строка приходит дважды
			t.whisper = req
			u.event, u.why = evWhisper, "whisper "+req
		}
	case "quasar-bridge starting":
		u.event, u.why = evBridgeStart, "bridge start"
		if t.screen {
			t.screen = false
			u.changed = t.state == stIdle
		}
	}
	return
}

// expire — предохранитель: если конец хода в логе так и не появился, возвращаемся в тишину.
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
