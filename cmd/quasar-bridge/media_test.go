package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTestKeyPair(t *testing.T) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "uniproxy.alice.yandex.net"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"uniproxy.alice.yandex.net"}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "server.pem"), filepath.Join(dir, "server.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestCheckTLSFiles(t *testing.T) {
	cert, key := writeTestKeyPair(t)
	if err := checkTLSFiles(config{}); err != nil {
		t.Fatalf("plain listener rejected: %v", err)
	}
	if err := checkTLSFiles(config{TLSCert: cert, TLSKey: key}); err != nil {
		t.Fatalf("valid key pair rejected: %v", err)
	}
	missing := filepath.Join(t.TempDir(), "nope.pem")
	err := checkTLSFiles(config{TLSCert: missing, TLSKey: key})
	if err == nil || !strings.Contains(err.Error(), "TLS certificate") {
		t.Fatalf("missing certificate accepted: %v", err)
	}
	if _, err := readConfig(configFile(t, `{"tls_cert":"`+missing+`","tls_key":"`+key+`"}`)); err != nil {
		t.Fatalf("readConfig must not open TLS files: %v", err)
	}
}

func TestReadConfigMediaListen(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"listen":"127.0.0.1:8443","media_listen":"127.0.0.1:8444"}`, true},
		{`{"listen":"127.0.0.1:8443","media_listen":"localhost:8444"}`, true},
		{`{"listen":"127.0.0.1:8443","media_listen":"[::1]:8444"}`, true},
		{`{"listen":"127.0.0.1:8443","media_listen":"0.0.0.0:8444"}`, false},
		{`{"listen":"127.0.0.1:8443","media_listen":"192.168.31.21:8444"}`, false},
		{`{"listen":"127.0.0.1:8443","media_listen":"127.0.0.1"}`, false},
		{`{"listen":"127.0.0.1:8443","media_listen":"127.0.0.1:8443"}`, false},
		{`{"listen":"0.0.0.0:8443","media_listen":"127.0.0.1:8443"}`, false},
	} {
		t.Run(tc.body, func(t *testing.T) {
			_, err := readConfig(configFile(t, tc.body))
			if (err == nil) != tc.ok {
				t.Fatalf("ok=%v err=%v", tc.ok, err)
			}
		})
	}
}

func TestMediaListenDrivesLocalAudioURLs(t *testing.T) {
	cfg := config{Listen: "127.0.0.1:8443", TLSCert: "cert", MediaListen: "127.0.0.1:8444"}
	if got := musicBaseURL(cfg); got != "http://127.0.0.1:8444" {
		t.Fatalf("music base %q", got)
	}
	if got := resolveFkCensorBaseURL(cfg); got != "http://127.0.0.1:8444" {
		t.Fatalf("fkcensor base %q", got)
	}
	cfg.MediaListen = ""
	if got := resolveFkCensorBaseURL(cfg); got != "http://127.0.0.1:8443" {
		t.Fatalf("legacy fkcensor base changed: %q", got)
	}
}

func TestStartMediaListenerServesAndStops(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	probe.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{"status":"ok"}`) })
	ctx, cancel := context.WithCancel(context.Background())
	server := startMediaListener(ctx, addr, mux)
	if server == nil {
		t.Fatal("listener not started")
	}
	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != `{"status":"ok"}` {
		t.Fatalf("body %q", body)
	}
	if resp, err := http.Get("http://" + addr + "/uni.ws"); err == nil {
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("media port must not serve the voice socket: %d", resp.StatusCode)
		}
	}
	if busy := startMediaListener(ctx, addr, mux); busy != nil {
		t.Fatal("second bind on a busy port must return nil")
	}
	cancel()
	deadline := time.Now().Add(3 * time.Second)
	for {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			break
		}
		c.Close()
		if time.Now().After(deadline) {
			t.Fatal("listener still open after cancel")
		}
		time.Sleep(50 * time.Millisecond)
	}
}
