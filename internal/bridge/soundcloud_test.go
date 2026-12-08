package bridge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

func newMockSoundCloudServer(t *testing.T) (*httptest.Server, *SoundCloudClient) {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><script crossorigin src="https://a-v2.sndcdn.com/assets/app-123.js"></script></html>`))
		case "/search/tracks":
			if r.URL.Query().Get("client_id") != "testclientid1234567890" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			q := strings.ToLower(r.URL.Query().Get("q"))
			var items []any
			if strings.Contains(q, "государств") {
				items = append(items, map[string]any{
					"id":                  int64(13628372),
					"title":               "Lumen - Государство (Remix)",
					"duration":            int64(160000),
					"playback_count":      int64(900000),
					"track_authorization": "auth-remix",
					"user":                map[string]any{"username": "DJRemix"},
					"media": map[string]any{
						"transcodings": []any{
							map[string]any{
								"url":     srv.URL + "/media/hls/13628372-remix",
								"snipped": false,
								"format":  map[string]any{"protocol": "hls", "mime_type": `audio/mp4; codecs="mp4a.40.2"`},
							},
						},
					},
				})
				items = append(items, map[string]any{
					"id":                  int64(164407715),
					"title":               "Lumen - Государство",
					"duration":            int64(159184),
					"playback_count":      int64(120000),
					"track_authorization": "auth-orig",
					"user":                map[string]any{"username": "LumenOfficial"},
					"media": map[string]any{
						"transcodings": []any{
							map[string]any{
								"url":     srv.URL + "/media/hls/164407715",
								"snipped": false,
								"format":  map[string]any{"protocol": "hls", "mime_type": `audio/mp4; codecs="mp4a.40.2"`},
							},
						},
					},
				})
			} else if strings.Contains(q, "сид") || strings.Contains(q, "рекоменд") {
				items = append(items, map[string]any{
					"id":                  int64(7770001),
					"title":               "Сид — Начало",
					"duration":            int64(210000),
					"playback_count":      int64(100000),
					"track_authorization": "auth-seed-1",
					"user":                map[string]any{"username": "Сид"},
					"media": map[string]any{
						"transcodings": []any{
							map[string]any{
								"url":     srv.URL + "/media/prog/7770001",
								"snipped": false,
								"format":  map[string]any{"protocol": "progressive", "mime_type": "audio/mpeg"},
							},
						},
					},
				})
			} else if strings.Contains(q, "шире") || strings.Contains(q, "центр") || strings.Contains(q, "плюх") {
				items = append(items, map[string]any{
					"id":                  int64(1949648051),
					"title":               "Давай делай шире круг (при уч. Витя АК, НоГГано & 5 Плюх)",
					"duration":            int64(328849),
					"playback_count":      int64(500000),
					"track_authorization": "auth-centr-1",
					"user":                map[string]any{"username": "CENTR"},
					"media": map[string]any{
						"transcodings": []any{
							map[string]any{
								"url":     srv.URL + "/media/prog/1949648051",
								"snipped": false,
								"format":  map[string]any{"protocol": "progressive", "mime_type": "audio/mpeg"},
							},
						},
					},
				})
				items = append(items, map[string]any{
					"id":                  int64(12567292),
					"title":               "Витя АК, НоГГано, Гуф, 5 плюх - Давай делай шире круг",
					"duration":            int64(328797),
					"playback_count":      int64(250000),
					"track_authorization": "auth-centr-2",
					"user":                map[string]any{"username": "BrataN"},
					"media": map[string]any{
						"transcodings": []any{
							map[string]any{
								"url":     srv.URL + "/media/hls/12567292",
								"snipped": false,
								"format":  map[string]any{"protocol": "hls", "mime_type": `audio/mp4; codecs="mp4a.40.2"`},
							},
						},
					},
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"collection": items})
		case "/media/hls/164407715":
			_ = json.NewEncoder(w).Encode(map[string]any{"url": srv.URL + "/cdn/164407715/playlist.m3u8"})
		case "/cdn/164407715/playlist.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-MAP:URI=\"" + srv.URL + "/cdn/164407715/init.mp4\"\n#EXTINF:10.0,\n" + srv.URL + "/cdn/164407715/seg0.m4s\n#EXTINF:10.0,\n" + srv.URL + "/cdn/164407715/seg1.m4s\n"))
		case "/cdn/164407715/init.mp4":
			_, _ = w.Write([]byte("FTYP_INIT_"))
		case "/cdn/164407715/seg0.m4s":
			_, _ = w.Write([]byte("SEG0_"))
		case "/cdn/164407715/seg1.m4s":
			_, _ = w.Write([]byte("SEG1"))
		case "/media/prog/1949648051":
			_ = json.NewEncoder(w).Encode(map[string]any{"url": srv.URL + "/cdn/1949648051/track.mp3"})
		case "/cdn/1949648051/track.mp3":
			w.Header().Set("Content-Type", "audio/mpeg")
			http.ServeContent(w, r, "track.mp3", time.Unix(0, 0), strings.NewReader("ID3_CENTR_MP3_STREAM"))
		case "/tracks/7770001/related":
			if r.URL.Query().Get("client_id") != "testclientid1234567890" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"collection": []any{
					map[string]any{
						"id":       int64(7770001),
						"title":    "Сид — Начало",
						"duration": int64(210000),
						"user":     map[string]any{"username": "Сид"},
						"media": map[string]any{"transcodings": []any{
							map[string]any{"url": srv.URL + "/media/prog/7770001", "snipped": false, "format": map[string]any{"protocol": "progressive", "mime_type": "audio/mpeg"}},
						}},
					},
					map[string]any{
						"id":       int64(7770002),
						"title":    "Encrypted Only Track",
						"duration": int64(195000),
						"user":     map[string]any{"username": "DRMUser"},
						"media": map[string]any{"transcodings": []any{
							map[string]any{"url": srv.URL + "/media/cbc/7770002", "snipped": false, "format": map[string]any{"protocol": "cbc-encrypted-hls", "mime_type": `audio/mp4; codecs="mp4a.40.2"`}},
						}},
					},
					map[string]any{
						"id":       int64(7770003),
						"title":    "Snipped Preview",
						"duration": int64(15000),
						"user":     map[string]any{"username": "PreviewUser"},
						"media": map[string]any{"transcodings": []any{
							map[string]any{"url": srv.URL + "/media/prog/7770003", "snipped": true, "format": map[string]any{"protocol": "progressive", "mime_type": "audio/mpeg"}},
						}},
					},
					map[string]any{
						"id":       int64(7770004),
						"title":    "Сид - Начало",
						"duration": int64(210000),
						"user":     map[string]any{"username": "Reuploader"},
						"media": map[string]any{"transcodings": []any{
							map[string]any{"url": srv.URL + "/media/prog/7770004", "snipped": false, "format": map[string]any{"protocol": "progressive", "mime_type": "audio/mpeg"}},
						}},
					},
					map[string]any{
						"id":       int64(7770005),
						"title":    "Второй Трек",
						"duration": int64(185000),
						"user":     map[string]any{"username": "Артист Б"},
						"media": map[string]any{"transcodings": []any{
							map[string]any{"url": srv.URL + "/media/prog/7770005", "snipped": false, "format": map[string]any{"protocol": "progressive", "mime_type": "audio/mpeg"}},
						}},
					},
					map[string]any{
						"id":       int64(7770006),
						"title":    "Третий Трек",
						"duration": int64(202000),
						"user":     map[string]any{"username": "Артист В"},
						"media": map[string]any{"transcodings": []any{
							map[string]any{"url": srv.URL + "/media/hls/7770006", "snipped": false, "format": map[string]any{"protocol": "hls", "mime_type": `audio/mp4; codecs="mp4a.40.2"`}},
						}},
					},
				},
			})
		case "/tracks/7770006/related":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"collection": []any{
					map[string]any{
						"id":       int64(7770001),
						"title":    "Сид — Начало",
						"duration": int64(210000),
						"user":     map[string]any{"username": "Сид"},
						"media": map[string]any{"transcodings": []any{
							map[string]any{"url": srv.URL + "/media/prog/7770001", "snipped": false, "format": map[string]any{"protocol": "progressive", "mime_type": "audio/mpeg"}},
						}},
					},
					map[string]any{
						"id":       int64(7770007),
						"title":    "Четвертый Трек",
						"duration": int64(199000),
						"user":     map[string]any{"username": "Артист Г"},
						"media": map[string]any{"transcodings": []any{
							map[string]any{"url": srv.URL + "/media/prog/7770007", "snipped": false, "format": map[string]any{"protocol": "progressive", "mime_type": "audio/mpeg"}},
						}},
					},
					map[string]any{
						"id":       int64(7770008),
						"title":    "Пятый Трек",
						"duration": int64(175000),
						"user":     map[string]any{"username": "Артист Д"},
						"media": map[string]any{"transcodings": []any{
							map[string]any{"url": srv.URL + "/media/prog/7770008", "snipped": false, "format": map[string]any{"protocol": "progressive", "mime_type": "audio/mpeg"}},
						}},
					},
					map[string]any{
						"id":       int64(7770009),
						"title":    "Шестой Трек",
						"duration": int64(180000),
						"user":     map[string]any{"username": "Артист Е"},
						"media": map[string]any{"transcodings": []any{
							map[string]any{"url": srv.URL + "/media/prog/7770009", "snipped": false, "format": map[string]any{"protocol": "progressive", "mime_type": "audio/mpeg"}},
						}},
					},
					map[string]any{
						"id":       int64(777010),
						"title":    "Седьмой Трек",
						"duration": int64(182000),
						"user":     map[string]any{"username": "Артист Ж"},
						"media": map[string]any{"transcodings": []any{
							map[string]any{"url": srv.URL + "/media/prog/777010", "snipped": false, "format": map[string]any{"protocol": "progressive", "mime_type": "audio/mpeg"}},
						}},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	sc := NewSoundCloudClient(SoundCloudConfig{ClientID: "testclientid1234567890"})
	sc.webBase = srv.URL
	sc.apiBase = srv.URL
	return srv, sc
}

func TestSoundCloudSearchFilteringAndAudioProxy(t *testing.T) {
	_, sc := newMockSoundCloudServer(t)

	// 1. Non-remix original should outrank remix even with fewer total plays.
	tracks, err := sc.Search(context.Background(), "включи Lumen Государство")
	if err != nil || len(tracks) < 2 {
		t.Fatalf("Search failed: tracks=%+v err=%v", tracks, err)
	}
	if tracks[0].ID != "164407715" {
		t.Fatalf("expected non-remix 164407715 first, got %s (%s)", tracks[0].ID, tracks[0].Title)
	}

	// 2. fMP4 playlist concatenation via /sc-audio/<id>.m4a
	req := httptest.NewRequest(http.MethodGet, "/sc-audio/164407715.m4a", nil)
	rec := httptest.NewRecorder()
	sc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "audio/mp4" {
		t.Fatalf("fMP4 proxy status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if got := rec.Body.String(); got != "FTYP_INIT_SEG0_SEG1" {
		t.Fatalf("concatenated fMP4 = %q, want FTYP_INIT_SEG0_SEG1", got)
	}

	// 3. Translit matching: Russian "центр шире круг" matches CENTR + progressive MP3 Range proxy.
	centrTracks, err := sc.Search(context.Background(), "включи центр шире круг")
	if err != nil || len(centrTracks) == 0 || centrTracks[0].ID != "1949648051" {
		t.Fatalf("CENTR search failed: tracks=%+v err=%v", centrTracks, err)
	}
	reqMP3 := httptest.NewRequest(http.MethodGet, "/sc-audio/1949648051.mp3", nil)
	reqMP3.Header.Set("Range", "bytes=0-8")
	recMP3 := httptest.NewRecorder()
	sc.ServeHTTP(recMP3, reqMP3)
	if recMP3.Code != http.StatusPartialContent || recMP3.Body.String() != "ID3_CENTR" {
		t.Fatalf("MP3 range status=%d body=%q", recMP3.Code, recMP3.Body.String())
	}
}

func TestNativeSoundCloudMismatchOpenSearchAndExplicit(t *testing.T) {
	_, sc := newMockSoundCloudServer(t)

	var mu sync.Mutex
	var downFrames []*wire.Frame
	up := func(ctx context.Context, k websocket.MessageType, data []byte) error { return nil }
	down := func(ctx context.Context, k websocket.MessageType, data []byte) error {
		f := wire.Decode(data, wire.ServerToClient)
		mu.Lock()
		downFrames = append(downFrames, &f)
		mu.Unlock()
		return nil
	}

	n := NewNative(context.Background(), up, down, &fakeMusicFallback{})
	n.FkCensor = NewFkCensorCatalog(FkCensorConfig{Disabled: true})
	n.FkCensorBaseURL = "http://127.0.0.1:8443"
	n.SoundCloud = sc
	defer n.Close()

	sendReq := func(id, text string, stream int64) {
		msg := &client.TClientMessage{
			Message: &client.TClientMessage_Event{
				Event: &client.TClientMessage_TEvent{
					Header: &header.TEventHeader{MessageId: id, StreamId: new(stream)},
					Event: &client.TClientMessage_TEvent_TextInput{
						TextInput: &request.TAliceRequestProto{
							Header: &request.TAliceRequestProto_THeader{RequestId: new(id), DialogId: new("dlg")},
							Request: &request.TAliceRequestProto_TRequest{
								Event: &common.TEvent{Type: common.EEventType_text_input.Enum(), Text: new(text)},
							},
						},
					},
				},
			},
		}
		b, _ := (wire.Frame{Client: msg, Prefix: []byte("AAPI")}).Marshal()
		if err := n.Client(context.Background(), websocket.MessageBinary, b); err != nil {
			t.Fatal(err)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 1. Mismatch guard: user wants "Lumen Государство", Yandex returns "Sid & Nancy".
	sendReq("req-mis-1", "Включи Lumen \"Государство\"", 10)
	wrongPayload, _ := structpb.NewStruct(map[string]any{
		"stream":   map[string]any{"id": "39412260", "url": "https://yandex.net/sid.mp4", "format": "MP3"},
		"metadata": map[string]any{"title": "Sid & Nancy", "subtitle": "Lumen"},
	})
	wrongMsg := &server.TServerMessage{
		Message: &server.TServerMessage_Event{
			Event: &server.TServerMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "srv-mis-1", RefMessageId: "req-mis-1"},
				Event: &server.TServerMessage_TEvent_AliceResponse{
					AliceResponse: &response.TAliceResponseProto{
						Response: &response.TAliceResponseProto_TResponse{
							Directives: []*directives.TDirective{
								{Type: "client_action", Name: "audio_play", PayloadType: &directives.TDirective_Payload{Payload: wrongPayload}},
							},
						},
					},
				},
			},
		},
	}
	bWrong, _ := (wire.Frame{Server: wrongMsg, Prefix: []byte("AAPI")}).Marshal()
	if err := n.Server(context.Background(), websocket.MessageBinary, bWrong); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	var scURL string
	for _, df := range downFrames {
		if ar := df.Server.GetEvent().GetAliceResponse(); ar != nil {
			for _, d := range ar.GetResponse().GetDirectives() {
				if d.GetName() == "audio_play" {
					scURL, _ = d.GetPayload().AsMap()["stream"].(map[string]any)["url"].(string)
				}
			}
		}
	}
	downFrames = nil
	mu.Unlock()
	if scURL != "http://127.0.0.1:8443/sc-audio/164407715.m4a" {
		t.Fatalf("mismatch override url = %q, want .../164407715.m4a", scURL)
	}

	// 2. Non-mismatch: user asks for "Lumen Государство" NO—ask for matching track "Леди Пиво", Yandex returns "Леди Пиво" -> untouched!
	sendReq("req-ok-1", "Включи Леди Пиво", 11)
	okPayload, _ := structpb.NewStruct(map[string]any{
		"stream":   map[string]any{"id": "80029858", "url": "https://yandex.net/lady.mp3", "format": "MP3"},
		"metadata": map[string]any{"title": "Леди Пиво", "subtitle": "Band"},
	})
	okMsg := &server.TServerMessage{
		Message: &server.TServerMessage_Event{
			Event: &server.TServerMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "srv-ok-1", RefMessageId: "req-ok-1"},
				Event: &server.TServerMessage_TEvent_AliceResponse{
					AliceResponse: &response.TAliceResponseProto{
						Response: &response.TAliceResponseProto_TResponse{
							Directives: []*directives.TDirective{
								{Type: "client_action", Name: "audio_play", PayloadType: &directives.TDirective_Payload{Payload: okPayload}},
							},
						},
					},
				},
			},
		},
	}
	bOK, _ := (wire.Frame{Server: okMsg, Prefix: []byte("AAPI")}).Marshal()
	_ = n.Server(context.Background(), websocket.MessageBinary, bOK)
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	var keptURL string
	for _, df := range downFrames {
		if ar := df.Server.GetEvent().GetAliceResponse(); ar != nil {
			for _, d := range ar.GetResponse().GetDirectives() {
				if d.GetName() == "audio_play" {
					keptURL, _ = d.GetPayload().AsMap()["stream"].(map[string]any)["url"].(string)
				}
			}
		}
	}
	downFrames = nil
	mu.Unlock()
	if keptURL != "https://yandex.net/lady.mp3" {
		t.Fatalf("matching Yandex track was modified unexpectedly: %q", keptURL)
	}

	// 3. Explicit SoundCloud command + "дальше" queue step.
	sendReq("req-exp-1", "Включи на саундклауде центр шире круг", 12)
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	var expURL, activeStreamID string
	for _, df := range downFrames {
		if ar := df.Server.GetEvent().GetAliceResponse(); ar != nil {
			for _, d := range ar.GetResponse().GetDirectives() {
				if d.GetName() == "audio_play" {
					st := d.GetPayload().AsMap()["stream"].(map[string]any)
					expURL, _ = st["url"].(string)
					activeStreamID, _ = st["id"].(string)
				}
			}
		}
	}
	downFrames = nil
	mu.Unlock()
	if expURL != "http://127.0.0.1:8443/sc-audio/1949648051.mp3" {
		t.Fatalf("explicit soundcloud url = %q", expURL)
	}

	nextMsg := &client.TClientMessage{
		Message: &client.TClientMessage_Event{
			Event: &client.TClientMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "req-sc-next", StreamId: new(int64(13))},
				Event: &client.TClientMessage_TEvent_TextInput{
					TextInput: &request.TAliceRequestProto{
						Header: &request.TAliceRequestProto_THeader{RequestId: new("req-sc-next")},
						Request: &request.TAliceRequestProto_TRequest{
							DeviceStateType: &request.TAliceRequestProto_TRequest_DeviceState{
								DeviceState: &device.TDeviceState{
									AudioPlayer: &device.TDeviceState_TAudioPlayer{
										PlayerState:      device.TDeviceState_TAudioPlayer_Playing.Enum(),
										CurrentlyPlaying: &device.TDeviceState_TAudioPlayer_TCurrentlyPlaying{StreamId: new(activeStreamID)},
									},
								},
							},
							Event: &common.TEvent{Type: common.EEventType_text_input.Enum(), Text: new("дальше")},
						},
					},
				},
			},
		},
	}
	bNext, _ := (wire.Frame{Client: nextMsg, Prefix: []byte("AAPI")}).Marshal()
	_ = n.Client(context.Background(), websocket.MessageBinary, bNext)
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	var stepURL string
	for _, df := range downFrames {
		if ar := df.Server.GetEvent().GetAliceResponse(); ar != nil {
			for _, d := range ar.GetResponse().GetDirectives() {
				if d.GetName() == "audio_play" {
					stepURL, _ = d.GetPayload().AsMap()["stream"].(map[string]any)["url"].(string)
				}
			}
		}
	}
	mu.Unlock()
	if stepURL != "http://127.0.0.1:8443/sc-audio/12567292.m4a" {
		t.Fatalf("soundcloud next track = %q, want .../12567292.m4a", stepURL)
	}
}

func TestSoundCloudOpenSearchRefusalAndFkCensorPriority(t *testing.T) {
	srv, sc := newMockSoundCloudServer(t)
	fkSrv, _ := newTestAudioServer(t)
	fkCat := NewFkCensorCatalog(FkCensorConfig{ListURL: fkSrv.URL + "/list_v2.json"})
	if err := fkCat.Refresh(context.Background()); err != nil {
		t.Fatalf("FkCensor Refresh failed: %v", err)
	}

	var mu sync.Mutex
	var downFrames []*wire.Frame
	fb := &fakeMusicFallback{}
	up := func(ctx context.Context, k websocket.MessageType, data []byte) error { return nil }
	down := func(ctx context.Context, k websocket.MessageType, data []byte) error {
		f := wire.Decode(data, wire.ServerToClient)
		mu.Lock()
		downFrames = append(downFrames, &f)
		mu.Unlock()
		return nil
	}

	n := NewNative(context.Background(), up, down, fb)
	n.FkCensor = fkCat
	n.FkCensorBaseURL = "http://127.0.0.1:8443"
	n.SoundCloud = sc
	defer n.Close()

	sendReq := func(id, text string, stream int64) {
		msg := &client.TClientMessage{
			Message: &client.TClientMessage_Event{
				Event: &client.TClientMessage_TEvent{
					Header: &header.TEventHeader{MessageId: id, StreamId: new(stream)},
					Event: &client.TClientMessage_TEvent_TextInput{
						TextInput: &request.TAliceRequestProto{
							Header: &request.TAliceRequestProto_THeader{RequestId: new(id), DialogId: new("dlg")},
							Request: &request.TAliceRequestProto_TRequest{
								Event: &common.TEvent{Type: common.EEventType_text_input.Enum(), Text: new(text)},
							},
						},
					},
				},
			},
		}
		b, _ := (wire.Frame{Client: msg, Prefix: []byte("AAPI")}).Marshal()
		if err := n.Client(context.Background(), websocket.MessageBinary, b); err != nil {
			t.Fatal(err)
		}
		time.Sleep(25 * time.Millisecond)
	}

	collectAudioURL := func() string {
		mu.Lock()
		defer mu.Unlock()
		var out string
		for _, df := range downFrames {
			if ar := df.Server.GetEvent().GetAliceResponse(); ar != nil {
				for _, d := range ar.GetResponse().GetDirectives() {
					if d.GetName() == "audio_play" {
						out, _ = d.GetPayload().AsMap()["stream"].(map[string]any)["url"].(string)
					}
				}
			}
		}
		downFrames = nil
		return out
	}

	// 1. OpenSearch fallback (open_search + screen_on) -> plays from SoundCloud.
	sendReq("req-os-1", "Включи Центр Шире круг", 20)
	osMsg := &server.TServerMessage{
		Message: &server.TServerMessage_Event{
			Event: &server.TServerMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "srv-os-1", RefMessageId: "req-os-1"},
				Event: &server.TServerMessage_TEvent_AliceResponse{
					AliceResponse: &response.TAliceResponseProto{
						Response: &response.TAliceResponseProto_TResponse{
							Directives: []*directives.TDirective{
								{Type: "client_action", Name: "open_search"},
								{Type: "client_action", Name: "screen_on"},
							},
						},
					},
				},
			},
		},
	}
	bOS, _ := (wire.Frame{Server: osMsg, Prefix: []byte("AAPI")}).Marshal()
	if err := n.Server(context.Background(), websocket.MessageBinary, bOS); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := collectAudioURL(); got != "http://127.0.0.1:8443/sc-audio/1949648051.mp3" {
		t.Fatalf("open_search SoundCloud fallback url = %q, want .../1949648051.mp3", got)
	}

	// 2. Cloud refusal on music request absent from FkCensor -> plays from SoundCloud (not LLM).
	sendReq("req-ref-sc-1", "Поставь Lumen Государство", 21)
	refMsg := &server.TServerMessage{
		Message: &server.TServerMessage_Event{
			Event: &server.TServerMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "srv-ref-sc-1", RefMessageId: "req-ref-sc-1"},
				Event: &server.TServerMessage_TEvent_AliceResponse{
					AliceResponse: &response.TAliceResponseProto{
						VoiceResponse: &response.TAliceResponseProto_TVoiceResponse{
							OutputSpeech: &response.TAliceResponseProto_TVoiceResponse_TOutputSpeech{
								Text: new("К сожалению, этого трека нет в Яндекс Музыке."),
							},
						},
					},
				},
			},
		},
	}
	bRef, _ := (wire.Frame{Server: refMsg, Prefix: []byte("AAPI")}).Marshal()
	if err := n.Server(context.Background(), websocket.MessageBinary, bRef); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := collectAudioURL(); got != "http://127.0.0.1:8443/sc-audio/164407715.m4a" {
		t.Fatalf("music refusal SoundCloud fallback url = %q, want .../164407715.m4a", got)
	}
	if fb.called {
		t.Fatal("LLM fallback must not be invoked when SoundCloud plays refused music")
	}

	// 3. FkCensor priority over SoundCloud: known FkCensor track uses /fkc-audio/ even with SoundCloud enabled.
	sendReq("req-fkc-1", "Включи Валентин Стрыкало Отель Кооператор", 22)
	fkRefMsg := &server.TServerMessage{
		Message: &server.TServerMessage_Event{
			Event: &server.TServerMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "srv-fkc-1", RefMessageId: "req-fkc-1"},
				Event: &server.TServerMessage_TEvent_AliceResponse{
					AliceResponse: &response.TAliceResponseProto{
						VoiceResponse: &response.TAliceResponseProto_TVoiceResponse{
							OutputSpeech: &response.TAliceResponseProto_TVoiceResponse_TOutputSpeech{
								Text: new("К сожалению, не смогла найти это."),
							},
						},
					},
				},
			},
		},
	}
	bFkRef, _ := (wire.Frame{Server: fkRefMsg, Prefix: []byte("AAPI")}).Marshal()
	if err := n.Server(context.Background(), websocket.MessageBinary, bFkRef); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := collectAudioURL(); got != "http://127.0.0.1:8443/fkc-audio/600000001000001.mp3" {
		t.Fatalf("expected FkCensor priority url .../600000001000001.mp3, got %q", got)
	}

	// 4. Non-music refusal must still fall back to LLM, not SoundCloud.
	sendReq("req-llm-1", "Кто написал войну и мир", 23)
	llmRefMsg := &server.TServerMessage{
		Message: &server.TServerMessage_Event{
			Event: &server.TServerMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "srv-llm-1", RefMessageId: "req-llm-1"},
				Event: &server.TServerMessage_TEvent_AliceResponse{
					AliceResponse: &response.TAliceResponseProto{
						VoiceResponse: &response.TAliceResponseProto_TVoiceResponse{
							OutputSpeech: &response.TAliceResponseProto_TVoiceResponse_TOutputSpeech{
								Text: new("К сожалению, не знаю ответа."),
							},
						},
					},
				},
			},
		},
	}
	bLLM, _ := (wire.Frame{Server: llmRefMsg, Prefix: []byte("AAPI")}).Marshal()
	if err := n.Server(context.Background(), websocket.MessageBinary, bLLM); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	if !fb.called {
		t.Fatal("expected non-music refusal to use LLM fallback")
	}

	// 5. Disabled config & validation checks.
	disabledSC := NewSoundCloudClient(SoundCloudConfig{Disabled: true})
	disabledSC.apiBase = srv.URL
	reqDisabled := httptest.NewRequest(http.MethodGet, "/sc-audio/1949648051.mp3", nil)
	recDisabled := httptest.NewRecorder()
	disabledSC.ServeHTTP(recDisabled, reqDisabled)
	if recDisabled.Code != http.StatusNotFound {
		t.Fatalf("disabled ServeHTTP status = %d, want 404", recDisabled.Code)
	}
	badCfg := SoundCloudConfig{RequestTimeoutMS: 200000}
	if err := badCfg.Validate(); err == nil {
		t.Fatal("expected SoundCloudConfig.Validate error for out-of-range timeout")
	}
}

func TestSoundCloudRelatedFilteringAndCallbacksDirective(t *testing.T) {
	_, sc := newMockSoundCloudServer(t)

	related, err := sc.Related(context.Background(), "7770001")
	if err != nil {
		t.Fatalf("Related failed: %v", err)
	}
	if len(related) != 3 {
		t.Fatalf("Related len = %d, want 3 (7770004 duplicate upload, 7770005, 7770006); got %+v", len(related), related)
	}
	for _, tr := range related {
		if tr.ID == "7770001" || tr.ID == "7770002" || tr.ID == "7770003" {
			t.Fatalf("Related did not filter unplayable/self track %s", tr.ID)
		}
	}

	dir, err := sc.MakeAudioPlayDirective(related[1], "sc-stream-1", "http://127.0.0.1:8443")
	if err != nil {
		t.Fatalf("MakeAudioPlayDirective failed: %v", err)
	}
	m := dir.GetPayload().AsMap()
	st, _ := m["stream"].(map[string]any)
	if dur, _ := st["duration_ms"].(float64); dur != float64(related[1].DurationMS) {
		t.Fatalf("stream.duration_ms = %v, want %d", st["duration_ms"], related[1].DurationMS)
	}
	cbs, ok := m["callbacks"].(map[string]any)
	if !ok {
		t.Fatalf("expected callbacks in audio_play payload, got %#v", m)
	}
	for key, wantName := range map[string]string{
		"on_started":  scCallbackStarted,
		"on_finished": scCallbackFinished,
		"on_stopped":  scCallbackStopped,
		"on_failed":   scCallbackFailed,
	} {
		cb, _ := cbs[key].(map[string]any)
		if cb["type"] != "server_action" || cb["name"] != wantName || cb["ignore_answer"] != false || cb["is_led_silent"] != true {
			t.Fatalf("callback %s = %#v, want server_action name=%s ignore_answer=false is_led_silent=true", key, cb, wantName)
		}
		pl, _ := cb["payload"].(map[string]any)
		if pl["stream_id"] != "sc-stream-1" || pl["track_id"] != related[1].ID {
			t.Fatalf("callback %s payload = %#v, want stream_id=sc-stream-1 track_id=%s", key, pl, related[1].ID)
		}
	}
}

func TestNativeSoundCloudAutoNextAndFailureHandling(t *testing.T) {
	_, sc := newMockSoundCloudServer(t)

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

	n := NewNative(context.Background(), up, down, &fakeMusicFallback{})
	n.FkCensor = NewFkCensorCatalog(FkCensorConfig{Disabled: true})
	n.FkCensorBaseURL = "http://127.0.0.1:8443"
	n.SoundCloud = sc
	defer n.Close()

	takeNextDirectives := func() (urlStr, streamID, trackID, nextActionName, nextStreamID, nextTrackID string, audioCount, nextCount int) {
		mu.Lock()
		defer mu.Unlock()
		for _, df := range downFrames {
			if ar := df.Server.GetEvent().GetAliceResponse(); ar != nil {
				for _, d := range ar.GetResponse().GetDirectives() {
					if d.GetName() == "audio_play" {
						audioCount++
						m := d.GetPayload().AsMap()
						st, _ := m["stream"].(map[string]any)
						urlStr, _ = st["url"].(string)
						streamID, _ = st["id"].(string)
						if cbs, ok := m["callbacks"].(map[string]any); ok {
							if fin, ok := cbs["on_finished"].(map[string]any); ok {
								if pl, ok := fin["payload"].(map[string]any); ok {
									trackID, _ = pl["track_id"].(string)
								}
							}
						}
					} else if d.GetType() == "server_action" && d.GetName() == scCallbackNext {
						nextCount++
						nextActionName = d.GetName()
						if d.GetIgnoreAnswer() || !d.GetIsLedSilent() {
							t.Fatalf("sc_next directive flags ignore_answer=%v is_led_silent=%v, want false/true", d.GetIgnoreAnswer(), d.GetIsLedSilent())
						}
						m := d.GetPayload().AsMap()
						nextStreamID, _ = m["stream_id"].(string)
						nextTrackID, _ = m["track_id"].(string)
					}
				}
			}
		}
		downFrames = nil
		return urlStr, streamID, trackID, nextActionName, nextStreamID, nextTrackID, audioCount, nextCount
	}
	takeNextAudioPlay := func() (urlStr, streamID, trackID string, count int) {
		u, s, tid, _, ns, _, c, nc := takeNextDirectives()
		if c > 0 && (nc != c || ns != s) {
			t.Fatalf("expected %d matching sc_next directives (s=%q), got nc=%d ns=%q", c, s, nc, ns)
		}
		return u, s, tid, c
	}

	sendServerActionWithState := func(msgID, actionName, cbStreamID, cbTrackID, playerStreamID string, playerStateEnum *device.TDeviceState_TAudioPlayer_TPlayerState, rawPayload bool) {
		evt := &common.TEvent{
			Type: common.EEventType_server_action.Enum(),
			Name: new(actionName),
		}
		if cbStreamID != "" || cbTrackID != "" {
			if rawPayload {
				raw, _ := json.Marshal(map[string]any{"stream_id": cbStreamID, "track_id": cbTrackID})
				evt.PayloadType = &common.TEvent_PayloadRaw{PayloadRaw: raw}
			} else {
				st, _ := structpb.NewStruct(map[string]any{"stream_id": cbStreamID, "track_id": cbTrackID})
				evt.PayloadType = &common.TEvent_Payload{Payload: st}
			}
		}
		var devState *device.TDeviceState
		if playerStreamID != "" || playerStateEnum != nil {
			ap := &device.TDeviceState_TAudioPlayer{PlayerState: playerStateEnum}
			if playerStreamID != "" {
				ap.CurrentlyPlaying = &device.TDeviceState_TAudioPlayer_TCurrentlyPlaying{StreamId: new(playerStreamID)}
			}
			devState = &device.TDeviceState{AudioPlayer: ap}
		}
		msg := &client.TClientMessage{
			Message: &client.TClientMessage_Event{
				Event: &client.TClientMessage_TEvent{
					Header: &header.TEventHeader{MessageId: msgID},
					Event: &client.TClientMessage_TEvent_TextInput{
						TextInput: &request.TAliceRequestProto{
							Header: &request.TAliceRequestProto_THeader{RequestId: new(msgID)},
							Request: &request.TAliceRequestProto_TRequest{
								DeviceStateType: &request.TAliceRequestProto_TRequest_DeviceState{DeviceState: devState},
								Event:           evt,
							},
						},
					},
				},
			},
		}
		b, _ := (wire.Frame{Client: msg, Prefix: []byte("AAPI")}).Marshal()
		if err := n.Client(context.Background(), websocket.MessageBinary, b); err != nil {
			t.Fatal(err)
		}
		time.Sleep(45 * time.Millisecond)
	}
	sendServerAction := func(msgID, actionName, cbStreamID, cbTrackID, playerStreamID string, rawPayload bool) {
		var st *device.TDeviceState_TAudioPlayer_TPlayerState
		if playerStreamID != "" {
			st = device.TDeviceState_TAudioPlayer_Playing.Enum()
		}
		sendServerActionWithState(msgID, actionName, cbStreamID, cbTrackID, playerStreamID, st, rawPayload)
	}

	// 1. Start SoundCloud playback for seed 7770001; response carries [audio_play, sc_next].
	startMsg := &client.TClientMessage{
		Message: &client.TClientMessage_Event{
			Event: &client.TClientMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "req-sc-seed", StreamId: new(int64(31))},
				Event: &client.TClientMessage_TEvent_TextInput{
					TextInput: &request.TAliceRequestProto{
						Header: &request.TAliceRequestProto_THeader{RequestId: new("req-sc-seed")},
						Request: &request.TAliceRequestProto_TRequest{
							Event: &common.TEvent{Type: common.EEventType_text_input.Enum(), Text: new("включи на саундклауде сид начало")},
						},
					},
				},
			},
		},
	}
	bStart, _ := (wire.Frame{Client: startMsg, Prefix: []byte("AAPI")}).Marshal()
	if err := n.Client(context.Background(), websocket.MessageBinary, bStart); err != nil {
		t.Fatal(err)
	}
	time.Sleep(60 * time.Millisecond)

	u1, s1, tid1, c1 := takeNextAudioPlay()
	if c1 != 1 || u1 != "http://127.0.0.1:8443/sc-audio/7770001.mp3" || tid1 != "7770001" {
		t.Fatalf("seed start got count=%d url=%q track_id=%q", c1, u1, tid1)
	}
	mu.Lock()
	upFrames = nil
	mu.Unlock()

	// 2a. Firmware callbacks (on_stopped Paused / Stopped / on_finished) are telemetry-only and emit 0 audio_play directives.
	sendServerActionWithState("cb-pause-1", scCallbackStopped, s1, "7770001", s1, device.TDeviceState_TAudioPlayer_Paused.Enum(), false)
	if _, _, _, cPause := takeNextAudioPlay(); cPause != 0 {
		t.Fatalf("paused on_stopped produced %d audio_play directives, want 0", cPause)
	}
	sendServerActionWithState("cb-stop-1", scCallbackStopped, s1, "7770001", s1, device.TDeviceState_TAudioPlayer_Stopped.Enum(), false)
	if _, _, _, cStop := takeNextAudioPlay(); cStop != 0 {
		t.Fatalf("stopped on_stopped produced %d audio_play directives, want 0", cStop)
	}

	// 2b. DirectiveSequencer prefetches sc_next while s1 is Playing; duplicate sc_next(s1) is idempotent.
	sendServerActionWithState("sc-next-1a", scCallbackNext, s1, "7770001", s1, device.TDeviceState_TAudioPlayer_Playing.Enum(), false)
	mu.Lock()
	leakedUp := len(upFrames)
	mu.Unlock()
	if leakedUp != 0 {
		t.Fatalf("sc_next server_action leaked %d frames to upstream cloud, want 0", leakedUp)
	}
	u2, s2, tid2, c2 := takeNextAudioPlay()
	if c2 != 1 || u2 != "http://127.0.0.1:8443/sc-audio/7770005.mp3" || tid2 != "7770005" || s2 == s1 {
		t.Fatalf("sc_next(s1) prefetch got count=%d url=%q track_id=%q s2=%q", c2, u2, tid2, s2)
	}
	sendServerActionWithState("sc-next-1b", scCallbackNext, s1, "7770001", s1, device.TDeviceState_TAudioPlayer_Playing.Enum(), false)
	u2Dup, s2Dup, tid2Dup, c2Dup := takeNextAudioPlay()
	if c2Dup != 1 || u2Dup != u2 || s2Dup != s2 || tid2Dup != tid2 {
		t.Fatalf("duplicate sc_next(s1) skipped track: got (%q,%q,%q), want (%q,%q,%q)", u2Dup, s2Dup, tid2Dup, u2, s2, tid2)
	}

	// 2c. Voice "дальше" while s1 is still Playing reuses the prefetched track (7770005) cleanly.
	nextVoiceMsg := &client.TClientMessage{
		Message: &client.TClientMessage_Event{
			Event: &client.TClientMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "req-voice-next", StreamId: new(int64(33))},
				Event: &client.TClientMessage_TEvent_TextInput{
					TextInput: &request.TAliceRequestProto{
						Header: &request.TAliceRequestProto_THeader{RequestId: new("req-voice-next")},
						Request: &request.TAliceRequestProto_TRequest{
							DeviceStateType: &request.TAliceRequestProto_TRequest_DeviceState{
								DeviceState: &device.TDeviceState{
									AudioPlayer: &device.TDeviceState_TAudioPlayer{
										PlayerState:      device.TDeviceState_TAudioPlayer_Playing.Enum(),
										CurrentlyPlaying: &device.TDeviceState_TAudioPlayer_TCurrentlyPlaying{StreamId: new(s1)},
									},
								},
							},
							Event: &common.TEvent{Type: common.EEventType_text_input.Enum(), Text: new("дальше")},
						},
					},
				},
			},
		},
	}
	bNextVoice, _ := (wire.Frame{Client: nextVoiceMsg, Prefix: []byte("AAPI")}).Marshal()
	if err := n.Client(context.Background(), websocket.MessageBinary, bNextVoice); err != nil {
		t.Fatal(err)
	}
	time.Sleep(45 * time.Millisecond)
	u2Voice, s2Voice, tid2Voice, c2Voice := takeNextAudioPlay()
	if c2Voice != 1 || u2Voice != u2 || s2Voice != s2 || tid2Voice != "7770005" {
		t.Fatalf("voice next while prefetched got count=%d url=%q s=%q tid=%q, want (%q,%q,7770005)", c2Voice, u2Voice, s2Voice, tid2Voice, u2, s2)
	}
	mu.Lock()
	upFrames = nil
	mu.Unlock()

	// 3. Stale stream_id sc_next must be ignored without starting another track.
	sendServerAction("sc-next-stale-1", scCallbackNext, s1, "7770001", "", false)
	if _, _, _, cStale := takeNextAudioPlay(); cStale != 0 {
		t.Fatalf("stale sc_next produced %d audio_play directives, want 0", cStale)
	}

	// 4. sc_next when device reports a different active stream must NOT hijack playback.
	sendServerAction("sc-next-hijack-1", scCallbackNext, s2, "7770005", "yandex-other-stream", false)
	if _, _, _, cHijack := takeNextAudioPlay(); cHijack != 0 {
		t.Fatalf("taken-over player sc_next produced %d audio_play directives, want 0", cHijack)
	}

	// 5. sc_next (PayloadRaw JSON path) prepares 7770006.m4a (s3) while s2 is Playing; on_started(s3) promotes s3.
	sendServerAction("sc-next-2", scCallbackNext, s2, "7770005", s2, true)
	u3, s3, tid3, c3 := takeNextAudioPlay()
	if c3 != 1 || u3 != "http://127.0.0.1:8443/sc-audio/7770006.m4a" || tid3 != "7770006" {
		t.Fatalf("sc_next(s2) got count=%d url=%q track_id=%q", c3, u3, tid3)
	}
	sendServerAction("cb-started-3", scCallbackStarted, s3, "7770006", s3, false)
	if _, _, _, cStarted := takeNextAudioPlay(); cStarted != 0 {
		t.Fatalf("on_started produced %d audio_play directives, want 0", cStarted)
	}

	// 6. sc_next on last prefetched item fetches /tracks/7770006/related, deduplicates 7770001 loop, prepares 7770007.
	sendServerAction("sc-next-3", scCallbackNext, s3, "7770006", s3, false)
	u4, s4, tid4, c4 := takeNextAudioPlay()
	if c4 != 1 || u4 != "http://127.0.0.1:8443/sc-audio/7770007.mp3" || tid4 != "7770007" {
		t.Fatalf("second-hop related got count=%d url=%q track_id=%q", c4, u4, tid4)
	}
	sendServerAction("cb-started-4", scCallbackStarted, s4, "7770007", s4, false)

	// 7. Fail streak (>3 consecutive on_failed telemetry) stops subsequent sc_next from advancing.
	for i := 0; i < 4; i++ {
		sendServerAction("cb-fail-streak-"+string(rune('a'+i)), scCallbackFailed, s4, tid4, s4, false)
	}
	sendServerAction("sc-next-fail-stop", scCallbackNext, s4, tid4, s4, false)
	if _, _, _, cntStop := takeNextAudioPlay(); cntStop != 0 {
		t.Fatalf("expected sc_next after 4 on_failed events to stop advancing, got %d directives", cntStop)
	}

	// 8. Unrelated server_action (e.g. @@mm_stack_engine_get_next) still passes to upstream unchanged.
	mu.Lock()
	upFrames = nil
	mu.Unlock()
	sendServerAction("cb-yandex-stack", "@@mm_stack_engine_get_next", "", "", "", false)
	mu.Lock()
	yandexUp := len(upFrames)
	mu.Unlock()
	if yandexUp != 1 {
		t.Fatalf("expected @@mm_stack_engine_get_next to forward upstream once, got %d", yandexUp)
	}

	// 9. Cloud clear_queue (e.g. user said "стоп") clears active SoundCloud session so subsequent sc_next does not advance.
	n.mu.Lock()
	n.audioQueueStreamID = "stop-test-stream"
	n.scFailStreak = 0
	n.mu.Unlock()
	stopReqMsg := &client.TClientMessage{
		Message: &client.TClientMessage_Event{
			Event: &client.TClientMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "req-stop-1", StreamId: new(int64(32))},
				Event: &client.TClientMessage_TEvent_TextInput{
					TextInput: &request.TAliceRequestProto{
						Header: &request.TAliceRequestProto_THeader{RequestId: new("req-stop-1")},
						Request: &request.TAliceRequestProto_TRequest{
							Event: &common.TEvent{Type: common.EEventType_text_input.Enum(), Text: new("стоп")},
						},
					},
				},
			},
		},
	}
	bStopReq, _ := (wire.Frame{Client: stopReqMsg, Prefix: []byte("AAPI")}).Marshal()
	if err := n.Client(context.Background(), websocket.MessageBinary, bStopReq); err != nil {
		t.Fatal(err)
	}
	time.Sleep(25 * time.Millisecond)
	srvMsg := &server.TServerMessage{
		Message: &server.TServerMessage_Event{
			Event: &server.TServerMessage_TEvent{
				Header: &header.TEventHeader{MessageId: "srv-stop-1", RefMessageId: "req-stop-1"},
				Event: &server.TServerMessage_TEvent_AliceResponse{
					AliceResponse: &response.TAliceResponseProto{
						Response: &response.TAliceResponseProto_TResponse{
							Directives: []*directives.TDirective{{Type: "client_action", Name: "clear_queue"}},
						},
					},
				},
			},
		},
	}
	bSrv, _ := (wire.Frame{Server: srvMsg, Prefix: []byte("AAPI")}).Marshal()
	if err := n.Server(context.Background(), websocket.MessageBinary, bSrv); err != nil {
		t.Fatal(err)
	}
	sendServerActionWithState("cb-after-clear", scCallbackNext, "stop-test-stream", tid4, "", device.TDeviceState_TAudioPlayer_Stopped.Enum(), false)
	if _, _, _, cAfterStop := takeNextAudioPlay(); cAfterStop != 0 {
		t.Fatalf("expected clear_queue to suppress later sc_next, got %d audio_play", cAfterStop)
	}
}

func TestNativeSoundCloudVoiceCommandsAndTrackInfo(t *testing.T) {
	_, sc := newMockSoundCloudServer(t)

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

	n := NewNative(context.Background(), up, down, &fakeMusicFallback{})
	n.FkCensor = NewFkCensorCatalog(FkCensorConfig{Disabled: true})
	n.FkCensorBaseURL = "http://127.0.0.1:8443"
	n.SoundCloud = sc
	n.ShouldListen = true
	defer n.Close()

	sendQuery := func(id string, streamID int64, text, playerStreamID string, playerStateEnum *device.TDeviceState_TAudioPlayer_TPlayerState, offsetMS *int32) {
		var devState *device.TDeviceState
		if playerStreamID != "" || playerStateEnum != nil || offsetMS != nil {
			ap := &device.TDeviceState_TAudioPlayer{
				PlayerState: playerStateEnum,
				OffsetMs:    offsetMS,
			}
			if playerStreamID != "" {
				ap.CurrentlyPlaying = &device.TDeviceState_TAudioPlayer_TCurrentlyPlaying{StreamId: new(playerStreamID)}
			}
			devState = &device.TDeviceState{AudioPlayer: ap}
		}
		msg := &client.TClientMessage{
			Message: &client.TClientMessage_Event{
				Event: &client.TClientMessage_TEvent{
					Header: &header.TEventHeader{MessageId: id, StreamId: new(streamID)},
					Event: &client.TClientMessage_TEvent_TextInput{
						TextInput: &request.TAliceRequestProto{
							Header: &request.TAliceRequestProto_THeader{RequestId: new(id)},
							Request: &request.TAliceRequestProto_TRequest{
								DeviceStateType: &request.TAliceRequestProto_TRequest_DeviceState{DeviceState: devState},
								Event:           &common.TEvent{Type: common.EEventType_text_input.Enum(), Text: new(text)},
							},
						},
					},
				},
			},
		}
		b, _ := (wire.Frame{Client: msg, Prefix: []byte("AAPI")}).Marshal()
		if err := n.Client(context.Background(), websocket.MessageBinary, b); err != nil {
			t.Fatal(err)
		}
		time.Sleep(45 * time.Millisecond)
	}

	takeResponses := func() (ttsOut string, audioDir *directives.TDirective, stopCount int, nextCount int, ttsGenTexts []string, upstreamTexts []string) {
		mu.Lock()
		defer mu.Unlock()
		for _, df := range downFrames {
			if ar := df.Server.GetEvent().GetAliceResponse(); ar != nil {
				if speech := ar.GetVoiceResponse().GetOutputSpeech().GetText(); speech != "" {
					ttsOut = speech
					if ar.GetVoiceResponse().GetShouldListen() {
						t.Fatalf("expected ShouldListen=false for playback answer %q", speech)
					}
				}
				for _, d := range ar.GetResponse().GetDirectives() {
					switch d.GetName() {
					case "audio_play":
						audioDir = d
					case "audio_stop":
						stopCount++
					case scCallbackNext:
						nextCount++
					}
				}
			}
		}
		for _, uf := range upFrames {
			if tg := uf.Client.GetEvent().GetTtsGenerate(); tg != nil {
				ttsGenTexts = append(ttsGenTexts, tg.GetText())
			}
			if ti := uf.Client.GetEvent().GetTextInput(); ti != nil {
				upstreamTexts = append(upstreamTexts, ti.GetRequest().GetEvent().GetText())
			}
		}
		downFrames = nil
		upFrames = nil
		return
	}

	// Seed queue manually with realistic SoundCloud item ("7. Animal Jazz - Стереолюбовь")
	s1 := "sc-stream-info-1"
	item1 := playableQueueItem{
		URL:        "http://127.0.0.1:8443/sc-audio/462344220.mp3",
		Title:      "7. Animal Jazz - Стереолюбовь",
		Subtitle:   "RandomUploader",
		Format:     fkCensorAudioFormatMP3,
		Source:     queueSourceSoundCloud,
		TrackID:    "462344220",
		DurationMS: 240000,
	}
	item2 := playableQueueItem{
		URL:        "http://127.0.0.1:8443/sc-audio/7770005.mp3",
		Title:      "Второй Трек",
		Subtitle:   "Второй Артист",
		Format:     fkCensorAudioFormatMP3,
		Source:     queueSourceSoundCloud,
		TrackID:    "7770005",
		DurationMS: 180000,
	}
	n.mu.Lock()
	n.audioQueue = []playableQueueItem{item1, item2}
	n.audioQueueIndex = 0
	n.audioQueueStreamID = s1
	n.mu.Unlock()

	// 1. "Исполнитель" asks artist -> splits "7. Animal Jazz - Стереолюбовь" cleanly and triggers TTS.
	sendQuery("q-artist", 41, "Исполнитель", s1, device.TDeviceState_TAudioPlayer_Playing.Enum(), new(int32(30000)))
	speech, _, _, _, ttsGen, upTexts := takeResponses()
	if !strings.Contains(speech, "Animal Jazz") || !strings.Contains(speech, "Стереолюбовь") || strings.Contains(speech, "7.") {
		t.Fatalf("artist response = %q, want Animal Jazz + Стереолюбовь without track number prefix", speech)
	}
	if len(ttsGen) != 1 || ttsGen[0] != speech || len(upTexts) != 0 {
		t.Fatalf("expected 1 TTS synthesis and 0 upstream text leaks, got tts=%v up=%v", ttsGen, upTexts)
	}

	// 2. "Кто что за песня играет сейчас?" asks track title (real ASR wording from station logs).
	sendQuery("q-track", 42, "Кто что за песня играет сейчас?", s1, device.TDeviceState_TAudioPlayer_Playing.Enum(), new(int32(35000)))
	speech, _, _, _, ttsGen, upTexts = takeResponses()
	if !strings.Contains(speech, "Сейчас играет") || !strings.Contains(speech, "Animal Jazz") || !strings.Contains(speech, "Стереолюбовь") {
		t.Fatalf("track info response = %q", speech)
	}
	if len(ttsGen) != 1 || len(upTexts) != 0 {
		t.Fatalf("expected 1 TTS and 0 upstream text leaks, got tts=%v up=%v", ttsGen, upTexts)
	}

	// 3. Different active stream ("yandex-stream") must NOT be intercepted.
	sendQuery("q-yandex", 43, "Исполнитель", "yandex-stream", device.TDeviceState_TAudioPlayer_Playing.Enum(), new(int32(10000)))
	speech, _, _, _, _, upTexts = takeResponses()
	if speech != "" || len(upTexts) != 1 || upTexts[0] != "Исполнитель" {
		t.Fatalf("expected yandex-stream query to forward upstream, got speech=%q up=%v", speech, upTexts)
	}

	// 4. "Пауза" emits audio_stop, saves 42000ms offset; info and "Продолжи" work even if station cleared StreamId on pause!
	sendQuery("q-pause", 44, "Пауза", s1, device.TDeviceState_TAudioPlayer_Playing.Enum(), new(int32(42000)))
	_, audioDir, stopCount, _, _, upTexts := takeResponses()
	if stopCount != 1 || audioDir != nil || len(upTexts) != 0 {
		t.Fatalf("pause got stop=%d audio=%v up=%v, want stop=1", stopCount, audioDir, upTexts)
	}

	sendQuery("q-artist-paused", 45, "Кто поет?", "", device.TDeviceState_TAudioPlayer_Stopped.Enum(), nil)
	speech, _, _, _, _, upTexts = takeResponses()
	if !strings.Contains(speech, "Animal Jazz") || len(upTexts) != 0 {
		t.Fatalf("paused artist info got speech=%q up=%v", speech, upTexts)
	}

	sendQuery("q-resume", 46, "Продолжи", "", device.TDeviceState_TAudioPlayer_Stopped.Enum(), nil)
	_, audioDir, _, nextCount, _, upTexts := takeResponses()
	if audioDir == nil || nextCount != 1 || len(upTexts) != 0 {
		t.Fatalf("resume got audio=%v next=%d up=%v", audioDir != nil, nextCount, upTexts)
	}
	stMap := audioDir.GetPayload().AsMap()["stream"].(map[string]any)
	sResume, _ := stMap["id"].(string)
	if off, _ := stMap["offset_ms"].(float64); off != 42000 || sResume == "" || sResume == s1 {
		t.Fatalf("resume stream = %#v, want offset_ms=42000 and new stream id", stMap)
	}

	// 5. "Перемотай на 1 минуту вперед" advances offset_ms to 102000.
	sendQuery("q-seek", 47, "Перемотай на 1 минуту вперед", sResume, device.TDeviceState_TAudioPlayer_Playing.Enum(), new(int32(42000)))
	_, audioDir, _, nextCount, _, _ = takeResponses()
	if audioDir == nil || nextCount != 1 {
		t.Fatalf("seek got audio=%v next=%d", audioDir != nil, nextCount)
	}
	stSeek := audioDir.GetPayload().AsMap()["stream"].(map[string]any)
	sSeek, _ := stSeek["id"].(string)
	if off, _ := stSeek["offset_ms"].(float64); off != 102000 {
		t.Fatalf("seek offset_ms = %v, want 102000", stSeek["offset_ms"])
	}

	// 6. "Повтори трек" restarts from offset_ms=0.
	sendQuery("q-restart", 48, "Повтори трек", sSeek, device.TDeviceState_TAudioPlayer_Playing.Enum(), new(int32(105000)))
	_, audioDir, _, nextCount, _, _ = takeResponses()
	if audioDir == nil || nextCount != 1 {
		t.Fatalf("restart got audio=%v next=%d", audioDir != nil, nextCount)
	}
	stRestart := audioDir.GetPayload().AsMap()["stream"].(map[string]any)
	sRestart, _ := stRestart["id"].(string)
	if off, _ := stRestart["offset_ms"].(float64); off != 0 {
		t.Fatalf("restart offset_ms = %v, want 0", stRestart["offset_ms"])
	}

	// 7. "Не нравится" skips to item2 ("Второй Артист — «Второй Трек»") and "Исполнитель" reports Subtitle artist.
	sendQuery("q-dislike", 49, "Не нравится этот трек", sRestart, device.TDeviceState_TAudioPlayer_Playing.Enum(), new(int32(5000)))
	_, audioDir, _, nextCount, _, _ = takeResponses()
	if audioDir == nil || nextCount != 1 {
		t.Fatalf("dislike got audio=%v next=%d", audioDir != nil, nextCount)
	}
	sNext, _ := audioDir.GetPayload().AsMap()["stream"].(map[string]any)["id"].(string)
	sendQuery("q-artist-2", 50, "Кто исполнитель?", sNext, device.TDeviceState_TAudioPlayer_Playing.Enum(), new(int32(4000)))
	speech, _, _, _, _, _ = takeResponses()
	if !strings.Contains(speech, "Второй Артист") || !strings.Contains(speech, "Второй Трек") {
		t.Fatalf("second track artist response = %q", speech)
	}

	// 8. "Стоп" clears session so later "Исполнитель" goes back to upstream.
	sendQuery("q-stop", 51, "Стоп", sNext, device.TDeviceState_TAudioPlayer_Playing.Enum(), new(int32(6000)))
	_, _, stopCount, _, _, _ = takeResponses()
	if stopCount != 1 {
		t.Fatalf("stop got stopCount=%d, want 1", stopCount)
	}
	sendQuery("q-after-stop", 52, "Исполнитель", "", device.TDeviceState_TAudioPlayer_Stopped.Enum(), nil)
	speech, _, _, _, _, upTexts = takeResponses()
	if speech != "" || len(upTexts) != 1 {
		t.Fatalf("expected query after stop to forward upstream, got speech=%q up=%v", speech, upTexts)
	}
}
