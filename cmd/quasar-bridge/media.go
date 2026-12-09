package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// startMediaListener serves local audio and /healthz over plain HTTP on a
// loopback address. A bind failure is logged but does not stop the bridge:
// voice keeps working, only local audio playback is affected.
func startMediaListener(ctx context.Context, addr string, handler http.Handler) *http.Server {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		slog.Error("media listener unavailable", "address", addr, "error", err)
		return nil
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	go func() {
		if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("media listener failed", "address", addr, "error", err)
		}
	}()
	slog.Info("media listening", "address", ln.Addr().String())
	return server
}
