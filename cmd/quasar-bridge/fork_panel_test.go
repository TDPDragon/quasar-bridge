package main

import (
	"slices"
	"testing"
)

func TestForkSettingsAreEditable(t *testing.T) {
	for _, path := range []string{"soundcloud.disabled", "soundcloud.request_timeout_ms", "fkcensor.disabled", "fkcensor.refresh_minutes", "fkcensor.request_timeout_ms", "smarttube.disabled", "smarttube.intent_delay_ms", "tts_replacements"} {
		if !slices.ContainsFunc(voiceSettings, func(s voiceSetting) bool { return s.Path == path && s.Restart }) {
			t.Errorf("%s is not an editable restart-required setting", path)
		}
	}
	// Endpoints, packages and cache paths must stay out of the panel.
	for _, path := range []string{"soundcloud.client_id", "soundcloud.cache_path", "fkcensor.list_url", "fkcensor.base_url", "fkcensor.cache_path", "smarttube.adb_address", "smarttube.package"} {
		if slices.ContainsFunc(voiceSettings, func(s voiceSetting) bool { return s.Path == path }) {
			t.Errorf("%s must not be editable from the panel", path)
		}
	}
}

func TestForkStatusFollowsConfigAndEnvironment(t *testing.T) {
	t.Setenv("QUASAR_AUTO_WHISPER", "0")
	t.Setenv("QUASAR_LLM_STREAM", "on")
	cfg, err := parseConfig([]byte(`{"mode":"observe","soundcloud":{"disabled":true},"tts_replacements":{"a":"b"}}`), true)
	if err != nil {
		t.Fatal(err)
	}
	got := forkStatus(cfg)
	want := map[string]any{"soundcloud": false, "fkcensor": true, "tv_apps": true, "whisper_detector": false, "whisper_acoustic": false, "llm_stream": true, "tts_replacements": 1}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %v, want %v", key, got[key], value)
		}
	}
	if _, err := parseConfig([]byte(`{"mode":"observe","smarttube":{"intent_delay_ms":10001}}`), true); err == nil {
		t.Error("intent_delay_ms above 10000 was accepted")
	}
}
