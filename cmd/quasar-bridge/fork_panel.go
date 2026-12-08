package main

import (
	"context"
	_ "embed"
	"log/slog"
	"os"
	"strings"
	"time"

	"quasarbridge/internal/update"
)

//go:embed diagnostics_fork.js
var forkJS string

// forkStatus reports Station Max fork features for the web panel. Values that
// are fixed at start by the environment are shown read-only; no secrets,
// endpoints or filesystem paths are included.
func forkStatus(cfg config) map[string]any {
	whisper, whisperSet := os.LookupEnv("QUASAR_AUTO_WHISPER")
	stream := false
	switch strings.ToLower(os.Getenv("QUASAR_LLM_STREAM")) {
	case "1", "true", "yes", "on":
		stream = true
	}
	return map[string]any{
		"soundcloud": !cfg.SoundCloud.Disabled,
		"fkcensor":   !cfg.FkCensor.Disabled,
		"tv_apps":    !cfg.SmartTube.Disabled,
		// The fork detector runs unless the variable is "0"; upstream acoustic
		// detection needs an explicit "1".
		"whisper_detector": whisper != "0",
		"whisper_acoustic": whisper == "1",
		"whisper_env":      map[string]any{"set": whisperSet, "value": whisper},
		"llm_stream":       stream,
		"assistant_model":  cfg.AssistantModel,
		"tts_replacements": len(cfg.TTSReplacements),
	}
}

// supervisedRestart lets installs kept alive by an external watchdog restart
// from the panel: the Station Max layout (/odm/bin plus watchdog.sh) is not the
// standalone app/bin layout the built-in restart requires. It is opt-in with
// QUASAR_SUPERVISED_RESTART=1 because exiting without a supervisor would leave
// the speaker without Bridge.
func supervisedRestart(next func(context.Context) (any, error)) func(context.Context) (any, error) {
	return func(ctx context.Context) (any, error) {
		result, err := next(ctx)
		if err == nil || os.Getenv("QUASAR_SUPERVISED_RESTART") != "1" {
			return result, err
		}
		go func() {
			// Let the HTTP response reach the panel before the process ends.
			time.Sleep(2 * time.Second)
			slog.Info("supervised_restart", "reason", "panel request")
			os.Exit(0)
		}()
		// Done is never closed: the restart stays pending until this process exits.
		return update.RestartResult{Status: "scheduled", Message: "Bridge exits in two seconds; the watchdog starts it again", Done: make(chan struct{})}, nil
	}
}
