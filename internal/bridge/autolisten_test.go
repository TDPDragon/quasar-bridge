package bridge

import (
	"context"
	"testing"

	"quasarbridge/internal/dialogue"
	"quasarbridge/internal/llm"
)

// A reply spoken in the speaker's own listening window after an LLM answer
// stays with the LLM even when it does not look like a follow-up phrase.
func TestAutoListenReplyContinuesLLMDialogue(t *testing.T) {
	var asked [][]llm.Message
	e := &Engine{LLM: completionFunc(func(_ context.Context, messages []llm.Message, structured bool) (string, error) {
		if structured {
			return `{"route":"yandex"}`, nil
		}
		asked = append(asked, messages)
		return "Какой это был сервис?", nil
	})}
	ctx := dialogue.WithSpeaker(t.Context(), "station")
	if got, err := e.Resolve(ctx, "спроси нейросеть: какой маскот был у сервиса"); err != nil || got.Route != "llm" {
		t.Fatal(got, err)
	}
	const reply = "Такая мордочка фиолетовая была"
	if got := e.Decide(ctx, reply); got.Route != "yandex" {
		t.Fatal("wake-word request without follow-up phrase should not inherit the dialogue", got)
	}
	listening := withAutoListen(ctx)
	decision := e.Decide(listening, reply)
	if decision.Route != "llm" || decision.Source != "dialogue" {
		t.Fatal("auto-listen reply left the LLM dialogue", decision)
	}
	if _, err := e.ResolveDecision(listening, reply, decision); err != nil {
		t.Fatal(err)
	}
	last := asked[len(asked)-1]
	if len(last) < 4 || last[len(last)-1].Content != reply {
		t.Fatalf("follow-up lost previous turn: %+v", last)
	}
	other := withAutoListen(dialogue.WithSpeaker(t.Context(), "another"))
	if got := e.Decide(other, reply); got.Route != "yandex" {
		t.Fatal("auto-listen without dialogue history must keep the default route", got)
	}
	if got := e.Decide(listening, "стоп"); got.Route == "llm" {
		t.Fatal("explicit command inside the listening window went to the LLM", got)
	}
}
