package bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	common "github.com/skrashevich/quasar-go-genproto/proto/alice/megamind/protos/common"
	device "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/common/device_state"
	directives "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/directives"
	request "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/events/alice_request"
	response "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/events/alice_response"
	header "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/events/common/event_header"
	client "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/protocol/client"
	server "github.com/skrashevich/quasar-go-genproto/proto/alice/protos/api/alicekit/protocol/server"
	"google.golang.org/protobuf/types/known/structpb"

	"quasarbridge/internal/wire"
)

func newTestAudioServer(t *testing.T) (*httptest.Server, map[string][]byte) {
	t.Helper()
	mp3Bytes := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x00"), make([]byte, 128)...)
	flacBytes := append([]byte("fLaC\x00\x00\x00\x22"), make([]byte, 128)...)
	files := map[string][]byte{
		"/tracks/110945082":       mp3Bytes,
		"/tracks/25427164":        flacBytes,
		"/tracks/600000001000001": mp3Bytes,
		"/tracks/600000001000002": mp3Bytes,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/list_v2.json" {
			host := strings.TrimPrefix(r.Host, "")
			payload := map[string]any{
				"sources": []any{
					map[string]any{
						"tracks": map[string]any{
							"110945082": map[string]any{
								"title":   "ДАВАЙ ТРАХАТЬСЯ В МАШИНЕ",
								"artists": []any{map[string]any{"id": 1, "name": "CUPSIZE"}},
							},
							"600000001000001": map[string]any{
								"title": "Отель Кооператор",
							},
							"600000001000002": map[string]any{
								"title": "Фанк",
							},
						},
						"albums": map[string]any{
							"2000000001": map[string]any{
								"title":   "Смирись и расслабься!",
								"artists": []any{map[string]any{"id": 2, "name": "Валентин Стрыкало"}},
								"volumes": []any{
									[]any{
										map[string]any{"id": "600000001000001"},
										map[string]any{"id": "600000001000002"},
									},
								},
							},
						},
						"tracksStorages": []any{
							map[string]any{
								"urlTemplate": "http://" + host + "/tracks/%%",
								"trackIds": []any{
									110945082,
									"25427164",
									map[string]any{"id": 600000001000001, "durationMs": 180000, "v": 1794434304},
									map[string]any{"id": "600000001000002", "durationMs": 175000, "v": 1794434305},
								},
							},
						},
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"v2-test"`)
			_ = json.NewEncoder(w).Encode(payload)
			return
		}
		data, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "track", time.Unix(0, 0), strings.NewReader(string(data)))
	}))
	t.Cleanup(srv.Close)
	return srv, files
}

func TestFkCensorCatalogSyncLookupAndProxy(t *testing.T) {
	srv, files := newTestAudioServer(t)
	cachePath := filepath.Join(t.TempDir(), "fkc_cache.json")
	cat := NewFkCensorCatalog(FkCensorConfig{
		ListURL:   srv.URL + "/list_v2.json",
		CachePath: cachePath,
	})
	if err := cat.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if got := cat.TrackCount(); got != 4 {
		t.Fatalf("TrackCount = %d, want 4", got)
	}

	// Numeric, string, and album-inherited metadata should all work.
	tr, ok := cat.Lookup("110945082:999")
	if !ok || tr.Title != "ДАВАЙ ТРАХАТЬСЯ В МАШИНЕ" {
		t.Fatalf("Lookup(110945082:999) = (%+v, %v)", tr, ok)
	}
	deletedTr, ok := cat.Lookup("600000001000001")
	if !ok || len(deletedTr.Artists) != 1 || deletedTr.Artists[0] != "Валентин Стрыкало" || deletedTr.AlbumTitle != "Смирись и расслабься!" {
		t.Fatalf("Album metadata propagation failed: %+v, %v", deletedTr, ok)
	}
	if !strings.Contains(deletedTr.RemoteURL, "?v=1794434304") {
		t.Fatalf("Expected version query in RemoteURL, got %q", deletedTr.RemoteURL)
	}

	// Reload from disk cache cleanly.
	cat2 := NewFkCensorCatalog(FkCensorConfig{ListURL: srv.URL + "/list_v2.json", CachePath: cachePath})
	if got := cat2.TrackCount(); got != 4 {
		t.Fatalf("Reloaded cache TrackCount = %d, want 4", got)
	}

	// Test HTTP /fkc-audio/ proxy for MP3 and FLAC + Range requests.
	req := httptest.NewRequest(http.MethodGet, "/fkc-audio/25427164.flac", nil)
	req.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	cat.ServeHTTP(rec, req)
	res := rec.Result()
	if res.StatusCode != http.StatusPartialContent {
		t.Fatalf("FLAC range status = %d, want 206", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); ct != "audio/flac" {
		t.Fatalf("FLAC Content-Type = %q, want audio/flac", ct)
	}
	if body := rec.Body.String(); body != "fLaC" {
		t.Fatalf("FLAC body = %q, want fLaC", body)
	}

	reqMP3 := httptest.NewRequest(http.MethodGet, "/fkc-audio/110945082.mp3", nil)
	recMP3 := httptest.NewRecorder()
	cat.ServeHTTP(recMP3, reqMP3)
	if recMP3.Code != http.StatusOK || recMP3.Header().Get("Content-Type") != "audio/mpeg" || recMP3.Body.Len() != len(files["/tracks/110945082"]) {
		t.Fatalf("MP3 proxy failed: status=%d ct=%q len=%d", recMP3.Code, recMP3.Header().Get("Content-Type"), recMP3.Body.Len())
	}
}

func TestFkCensorRewriteAudioPlayAndUntouchedNonMatch(t *testing.T) {
	srv, _ := newTestAudioServer(t)
	cat := NewFkCensorCatalog(FkCensorConfig{ListURL: srv.URL + "/list_v2.json"})
	if err := cat.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}

	// 1. Censored track (FLAC) with decode_key + urls + glagol_metadata track id.
	payloadFLAC, _ := structpb.NewStruct(map[string]any{
		"stream": map[string]any{
			"id":          "yandex-stream-1",
			"url":         "https://s123.storage.yandex.net/enc.flac",
			"urls":        []any{"https://s123.storage.yandex.net/enc.flac"},
			"format":      "AAC",
			"decode_key":  "deadbeef",
			"encryption":  "aes128ctr",
			"type":        "Track",
			"offset_ms":   12000,
		},
		"metadata": map[string]any{
			"title": "Старое название",
			"glagol_metadata": map[string]any{
				"music_metadata": map[string]any{
					"id": "25427164",
				},
			},
		},
	})
	resp := &response.TAliceResponseProto{
		Response: &response.TAliceResponseProto_TResponse{
			Directives: []*directives.TDirective{
				{Type: "client_action", Name: "audio_play", PayloadType: &directives.TDirective_Payload{Payload: payloadFLAC}},
			},
		},
	}
	if !cat.HasMatchInResponse(resp) {
		t.Fatal("HasMatchInResponse returned false for known track")
	}
	ids, changed := cat.RewriteAliceResponse(context.Background(), resp, "http://127.0.0.1:8443")
	if !changed || len(ids) != 1 || ids[0] != "25427164" {
		t.Fatalf("RewriteAliceResponse = (%v, %v), want ([25427164], true)", ids, changed)
	}
	gotStream := resp.Response.Directives[0].GetPayload().AsMap()["stream"].(map[string]any)
	if gotStream["url"] != "http://127.0.0.1:8443/fkc-audio/25427164.flac" {
		t.Fatalf("rewritten url = %v", gotStream["url"])
	}
	if gotStream["format"] != "FLAC" {
		t.Fatalf("rewritten format = %v, want FLAC", gotStream["format"])
	}
	if _, hasKey := gotStream["decode_key"]; hasKey {
		t.Fatal("decode_key must be removed")
	}
	if _, hasEnc := gotStream["encryption"]; hasEnc {
		t.Fatal("encryption must be removed")
	}

	// 2. Clean Yandex track must remain untouched.
	cleanPayload, _ := structpb.NewStruct(map[string]any{
		"stream": map[string]any{
			"id":         "99999999",
			"url":        "https://yandex.net/clean.mp3",
			"decode_key": "keep-me",
			"format":     "MP3",
		},
	})
	cleanResp := &response.TAliceResponseProto{
		Response: &response.TAliceResponseProto_TResponse{
			Directives: []*directives.TDirective{
				{Type: "client_action", Name: "audio_play", PayloadType: &directives.TDirective_Payload{Payload: cleanPayload}},
			},
		},
	}
	if cat.HasMatchInResponse(cleanResp) {
		t.Fatal("HasMatchInResponse must return false for non-FkCensor track")
	}
	if _, changed := cat.RewriteAliceResponse(context.Background(), cleanResp, "http://127.0.0.1:8443"); changed {
		t.Fatal("non-FkCensor response must not be modified")
	}
	if cleanResp.Response.Directives[0].GetPayload().AsMap()["stream"].(map[string]any)["decode_key"] != "keep-me" {
		t.Fatal("clean track decode_key was altered")
	}
}

type fakeMusicFallback struct {
	called bool
}

func (f *fakeMusicFallback) Resolve(ctx context.Context, text string) (Resolution, error) {
	return Resolution{Route: "yandex"}, nil
}

func (f *fakeMusicFallback) Fallback(ctx context.Context, text string) (Resolution, error) {
	f.called = true
	return Resolution{Route: "llm", Answer: "LLM answer"}, nil
}

func TestNativeAutoNextAndRefusalPlayback(t *testing.T) {
	srv, _ := newTestAudioServer(t)
	cat := NewFkCensorCatalog(FkCensorConfig{ListURL: srv.URL + "/list_v2.json"})
	if err := cat.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var upFrames, downFrames []*wire.Frame
	up := func(ctx context.Context, k websocket.MessageType, data []byte) error {
		f := wire.Decode(data, wire.ClientToServer)
		mu.Lock()
		upFrames = append(upFrames, &f)
		mu.Unlock()
		return nil
	}
	down := func(ctx context.Context, k websocket.MessageType, data []byte) error {
		f := wire.Decode(data, wire.ServerToClient)
		mu.Lock()
		downFrames = append(downFrames, &f)
		mu.Unlock()
		return nil
	}
	fb := &fakeMusicFallback{}
	n := NewNative(context.Background(), up, down, fb)
	n.FkCensor = cat
	n.FkCensorBaseURL = "http://127.0.0.1:8443"
	defer n.Close()

	// 1. Unmatched server-initiated auto-next frame (@@mm_stack_engine_get_next, p == nil).
	nextPayload, _ := structpb.NewStruct(map[string]any{
		"stream": map[string]any{"id": "110945082", "url": "https://censored/110945082.mp3", "format": "MP3"},
	})
	autoNextMsg := &server.TServerMessage{
		Message: &server.TServerMessage_Event{
			Event: &server.TServerMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "srv-auto-1", RefMessageId: "unknown-req"},
				Event: &server.TServerMessage_TEvent_AliceResponse{
					AliceResponse: &response.TAliceResponseProto{
						Response: &response.TAliceResponseProto_TResponse{
							Directives: []*directives.TDirective{
								{Type: "client_action", Name: "audio_play", PayloadType: &directives.TDirective_Payload{Payload: nextPayload}},
							},
						},
					},
				},
			},
		},
	}
	b, err := (wire.Frame{Server: autoNextMsg, Prefix: []byte("AAPI")}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Server(context.Background(), websocket.MessageBinary, b); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if len(downFrames) != 1 {
		mu.Unlock()
		t.Fatalf("downFrames = %d, want 1", len(downFrames))
	}
	rewrittenURL := downFrames[0].Server.GetEvent().GetAliceResponse().GetResponse().GetDirectives()[0].GetPayload().AsMap()["stream"].(map[string]any)["url"]
	downFrames = nil
	mu.Unlock()
	if rewrittenURL != "http://127.0.0.1:8443/fkc-audio/110945082.mp3" {
		t.Fatalf("auto-next frame was not rewritten: url=%v", rewrittenURL)
	}

	// 2. Deleted track requested by voice -> cloud refuses -> FkCensor plays locally & bypasses LLM fallback.
	reqMsg := &client.TClientMessage{
		Message: &client.TClientMessage_Event{
			Event: &client.TClientMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "req-del-1", StreamId: new(int64(5))},
				Event: &client.TClientMessage_TEvent_TextInput{
					TextInput: &request.TAliceRequestProto{
						Header: &request.TAliceRequestProto_THeader{RequestId: new("req-del-1"), DialogId: new("dlg")},
						Request: &request.TAliceRequestProto_TRequest{
							Event: &common.TEvent{
								Type: common.EEventType_text_input.Enum(),
								Text: new("включи валентин стрыкало отель кооператор"),
							},
						},
					},
				},
			},
		},
	}
	reqBytes, _ := (wire.Frame{Client: reqMsg, Prefix: []byte("AAPI")}).Marshal()
	if err := n.Client(context.Background(), websocket.MessageBinary, reqBytes); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)

	refusalMsg := &server.TServerMessage{
		Message: &server.TServerMessage_Event{
			Event: &server.TServerMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "srv-ref-1", RefMessageId: "req-del-1"},
				Event: &server.TServerMessage_TEvent_AliceResponse{
					AliceResponse: &response.TAliceResponseProto{
						VoiceResponse: &response.TAliceResponseProto_TVoiceResponse{
							OutputSpeech: &response.TAliceResponseProto_TVoiceResponse_TOutputSpeech{
								Text: new("К сожалению, я не нашла такую песню."),
							},
						},
						Response: &response.TAliceResponseProto_TResponse{
							Directives: []*directives.TDirective{{Type: "client_action", Name: "tts_play_placeholder"}},
						},
					},
				},
			},
		},
	}
	refBytes, _ := (wire.Frame{Server: refusalMsg, Prefix: []byte("AAPI")}).Marshal()
	if err := n.Server(context.Background(), websocket.MessageBinary, refBytes); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)

	if fb.called {
		t.Fatal("LLM Fallback must NOT be called when FkCensor matched a refused music request")
	}
	mu.Lock()
	var played *response.TAliceResponseProto
	for _, df := range downFrames {
		if ar := df.Server.GetEvent().GetAliceResponse(); ar != nil {
			played = ar
		}
	}
	downFrames = nil
	mu.Unlock()
	if played == nil || len(played.GetResponse().GetDirectives()) != 1 {
		t.Fatalf("expected 1 audio_play directive, got %v", played)
	}
	d := played.GetResponse().GetDirectives()[0]
	if d.GetName() != "audio_play" {
		t.Fatalf("directive name = %q, want audio_play", d.GetName())
	}
	streamMap := d.GetPayload().AsMap()["stream"].(map[string]any)
	if streamMap["url"] != "http://127.0.0.1:8443/fkc-audio/600000001000001.mp3" {
		t.Fatalf("refusal playback url = %v", streamMap["url"])
	}

	// 3. Album refusal + "дальше" next-track navigation using active StreamID.
	reqAlbum := &client.TClientMessage{
		Message: &client.TClientMessage_Event{
			Event: &client.TClientMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "req-alb-1", StreamId: new(int64(6))},
				Event: &client.TClientMessage_TEvent_TextInput{
					TextInput: &request.TAliceRequestProto{
						Header: &request.TAliceRequestProto_THeader{RequestId: new("req-alb-1"), DialogId: new("dlg")},
						Request: &request.TAliceRequestProto_TRequest{
							Event: &common.TEvent{
								Type: common.EEventType_text_input.Enum(),
								Text: new("включи альбом смирись и расслабься"),
							},
						},
					},
				},
			},
		},
	}
	bAlb, _ := (wire.Frame{Client: reqAlbum, Prefix: []byte("AAPI")}).Marshal()
	_ = n.Client(context.Background(), websocket.MessageBinary, bAlb)
	time.Sleep(30 * time.Millisecond)
	refAlbum := &server.TServerMessage{
		Message: &server.TServerMessage_Event{
			Event: &server.TServerMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "srv-alb-1", RefMessageId: "req-alb-1"},
				Event: &server.TServerMessage_TEvent_AliceResponse{
					AliceResponse: &response.TAliceResponseProto{
						VoiceResponse: &response.TAliceResponseProto_TVoiceResponse{
							OutputSpeech: &response.TAliceResponseProto_TVoiceResponse_TOutputSpeech{
								Text: new("Я не нашла этот альбом."),
							},
						},
					},
				},
			},
		},
	}
	bRefAlb, _ := (wire.Frame{Server: refAlbum, Prefix: []byte("AAPI")}).Marshal()
	_ = n.Server(context.Background(), websocket.MessageBinary, bRefAlb)
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	var activeStreamID string
	for _, df := range downFrames {
		if ar := df.Server.GetEvent().GetAliceResponse(); ar != nil {
			for _, dir := range ar.GetResponse().GetDirectives() {
				if dir.GetName() == "audio_play" {
					activeStreamID, _ = dir.GetPayload().AsMap()["stream"].(map[string]any)["id"].(string)
				}
			}
		}
	}
	downFrames = nil
	mu.Unlock()
	if activeStreamID == "" {
		t.Fatal("missing active stream ID for album playback")
	}

	nextTrackReq := &client.TClientMessage{
		Message: &client.TClientMessage_Event{
			Event: &client.TClientMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "req-next-1", StreamId: new(int64(7))},
				Event: &client.TClientMessage_TEvent_TextInput{
					TextInput: &request.TAliceRequestProto{
						Header: &request.TAliceRequestProto_THeader{RequestId: new("req-next-1")},
						Request: &request.TAliceRequestProto_TRequest{
							DeviceStateType: &request.TAliceRequestProto_TRequest_DeviceState{
								DeviceState: &device.TDeviceState{
									AudioPlayer: &device.TDeviceState_TAudioPlayer{
										PlayerState:      device.TDeviceState_TAudioPlayer_Playing.Enum(),
										CurrentlyPlaying: &device.TDeviceState_TAudioPlayer_TCurrentlyPlaying{StreamId: new(activeStreamID)},
									},
								},
							},
							Event: &common.TEvent{
								Type: common.EEventType_text_input.Enum(),
								Text: new("дальше"),
							},
						},
					},
				},
			},
		},
	}
	bNext, _ := (wire.Frame{Client: nextTrackReq, Prefix: []byte("AAPI")}).Marshal()
	_ = n.Client(context.Background(), websocket.MessageBinary, bNext)
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	var steppedURL string
	for _, df := range downFrames {
		if ar := df.Server.GetEvent().GetAliceResponse(); ar != nil {
			for _, dir := range ar.GetResponse().GetDirectives() {
				if dir.GetName() == "audio_play" {
					steppedURL, _ = dir.GetPayload().AsMap()["stream"].(map[string]any)["url"].(string)
				}
			}
		}
	}
	mu.Unlock()
	if steppedURL != "http://127.0.0.1:8443/fkc-audio/600000001000002.mp3" {
		t.Fatalf("expected second album track on 'дальше', got %q", steppedURL)
	}
}

func TestFkCensorNonMusicAndDisabledAreUntouched(t *testing.T) {
	srv, _ := newTestAudioServer(t)
	cat := NewFkCensorCatalog(FkCensorConfig{ListURL: srv.URL + "/list_v2.json"})
	if err := cat.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}

	if m, ok := cat.MatchRefusedQuery("включи на ютубе фанк", "К сожалению, не могу", true); ok {
		t.Fatalf("YouTube TV query must not match FkCensor music: %+v", m)
	}
	if m, ok := cat.MatchRefusedQuery("расскажи про отель кооператор", "Я не знаю.", true); ok {
		t.Fatalf("Non-music informational query must not match FkCensor music: %+v", m)
	}
	if m, ok := cat.MatchRefusedQuery("включи фанк", "Окей, вот радио", false); ok {
		t.Fatalf("Non-refusal response must not trigger fallback playback: %+v", m)
	}

	disabled := NewFkCensorCatalog(FkCensorConfig{Disabled: true, ListURL: srv.URL + "/list_v2.json"})
	if !disabled.Disabled() || disabled.TrackCount() != 0 {
		t.Fatalf("Disabled catalog should be inactive, got count=%d", disabled.TrackCount())
	}
	if _, ok := disabled.Search("отель кооператор"); ok {
		t.Fatal("Disabled catalog must not return search matches")
	}
}
