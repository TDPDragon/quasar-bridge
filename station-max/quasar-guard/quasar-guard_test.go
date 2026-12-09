package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCAClassificationAndPatch(t *testing.T) {
	original := []byte("original CA bundle\n")
	c := &certificateBundle{originalHash: hash(original), suffix: []byte("\nlocal CA\n")}
	expected := append(append([]byte(nil), original...), c.suffix...)
	for _, tc := range []struct {
		name string
		data []byte
		want caState
	}{
		{"original", original, caOriginal},
		{"patched", expected, caPatched},
		{"unexpected", []byte("other"), caUnknown},
		{"partial", expected[:len(expected)-1], caUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := c.classify(tc.data); got != tc.want {
				t.Fatalf("classify(%q) = %v, want %v", tc.data, got, tc.want)
			}
		})
	}
	path := filepath.Join(t.TempDir(), "bundle")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := c.patchFile(f, path); err != nil || !changed {
		t.Fatalf("patch: changed=%v err=%v", changed, err)
	}
	if changed, err := c.patchFile(f, path); err != nil || changed {
		t.Fatalf("repeat patch: changed=%v err=%v", changed, err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || before.Mode() != after.Mode() {
		t.Fatal("patch changed inode or mode")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, expected) {
		t.Fatalf("patched contents=%q err=%v, want %q", got, err, expected)
	}
}

func TestPatchRefusesReplacedFile(t *testing.T) {
	original := []byte("original")
	c := &certificateBundle{originalHash: hash(original), suffix: []byte("\nCA")}
	path := filepath.Join(t.TempDir(), "bundle")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if changed, err := c.patchFile(f, path); err == nil || changed {
		t.Fatalf("replacement accepted: changed=%v err=%v", changed, err)
	}
	for _, p := range []string{path, path + ".old"} {
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, original) {
			t.Fatalf("%s changed: %q err=%v", p, got, err)
		}
	}
}

const testNAT = "-P OUTPUT ACCEPT\n-N QB_UNIPROXY\n" +
	"-A OUTPUT -p tcp -m tcp --dport 443 -m owner --uid-owner 10039 -j QB_UNIPROXY\n" +
	"-A QB_UNIPROXY -d 213.180.204.80/32 -p tcp -j REDIRECT --to-ports 8443\n"

func TestFirewallParsing(t *testing.T) {
	s := parseNAT(testNAT)
	if !s.chainExists || len(s.jumps) != 1 || len(s.rules["213.180.204.80"]) != 1 ||
		s.foreignJump || s.unexpectedRule {
		t.Fatalf("unexpected snapshot: %+v", s)
	}
	s = parseNAT(strings.Replace(testNAT, "--uid-owner 10039", "--uid-owner 10039-10039", 1))
	if len(s.jumps) != 1 {
		t.Fatalf("UID range normalization failed: %+v", s)
	}
	s = parseNAT(strings.Replace(testNAT, "--uid-owner 10039", "--uid-owner 10041", 1))
	if !s.foreignJump || len(s.jumps) != 0 {
		t.Fatalf("foreign jump treated as managed: %+v", s)
	}
	s = parseNAT(strings.Replace(testNAT, "--to-ports 8443", "--to-ports 1234", 1))
	if !s.unexpectedRule {
		t.Fatal("unexpected port accepted")
	}
}

func TestFirewallStableOnlyReads(t *testing.T) {
	calls := 0
	g := &guard{runIPTables: func(_ context.Context, args ...string) (string, error) {
		calls++
		if len(args) != 1 || args[0] != "-S" {
			t.Fatalf("unexpected mutation: %v", args)
		}
		return testNAT, nil
	}}
	ips := map[string]time.Time{"213.180.204.80": time.Now().Add(ipRetention)}
	if err := g.reconcileFirewall(context.Background(), ips, true); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls=%d, want 1", calls)
	}
}

func TestFirewallErrorsNotAbsence(t *testing.T) {
	wantErr := errors.New("iptables unavailable")
	g := &guard{runIPTables: func(_ context.Context, args ...string) (string, error) {
		if args[0] != "-S" {
			t.Fatalf("unexpected mutation after failed listing: %v", args)
		}
		return "", wantErr
	}}
	for _, want := range []bool{false, true} {
		if err := g.reconcileFirewall(context.Background(), nil, want); !errors.Is(err, wantErr) {
			t.Fatalf("want=%v: got %v, want original error", want, err)
		}
	}
}

func TestFirewallRemovalVerified(t *testing.T) {
	for _, removed := range []bool{true, false} {
		calls := 0
		g := &guard{runIPTables: func(_ context.Context, args ...string) (string, error) {
			calls++
			switch calls {
			case 1:
				return testNAT, nil
			case 2:
				if args[0] != "-D" || args[1] != "OUTPUT" {
					t.Fatalf("unexpected removal: %v", args)
				}
				return "", nil
			case 3:
				if !removed {
					return testNAT, nil
				}
				return "-P OUTPUT ACCEPT\n-N QB_UNIPROXY\n", nil
			default:
				t.Fatalf("unexpected call: %v", args)
				return "", nil
			}
		}}
		err := g.reconcileFirewall(context.Background(), nil, false)
		if (err == nil) != removed || calls != 3 {
			t.Fatalf("removed=%v err=%v calls=%d", removed, err, calls)
		}
	}
}

func TestFirewallSchedule(t *testing.T) {
	now := time.Now()
	next := now.Add(firewallInterval)
	if firewallDue(now.Add(healthInterval), next, true, true, true, false) {
		t.Fatal("stable rule set checked after one health tick")
	}
	if !firewallDue(now, next, true, true, false, false) {
		t.Fatal("disable transition delayed")
	}
	if !firewallDue(now, next, true, true, true, true) {
		t.Fatal("IP change delayed")
	}
	if !firewallDue(now, next, false, true, true, false) {
		t.Fatal("unknown firewall state not retried")
	}
	if !firewallDue(next, next, true, true, true, false) {
		t.Fatal("periodic check not performed")
	}
}

func TestBootMarker(t *testing.T) {
	id := []byte("current-boot\n")
	path := filepath.Join(t.TempDir(), "guard.bootid")
	for _, tc := range []struct {
		data []byte
		want bootState
	}{
		{[]byte("older-boot\n"), bootNew},
		{append(append([]byte(nil), id...), []byte("attempted\n")...), bootAttempted},
		{id, bootDone},
	} {
		if err := writeMarker(path, tc.data); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if state := markerState(got, id); state != tc.want {
			t.Fatalf("marker %q: state=%v want=%v", got, state, tc.want)
		}
	}
}

func TestWatcherEventAndCancellation(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "system")
	if err := os.Mkdir(system, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(system, "quasar.cfg")
	if err := os.WriteFile(path, []byte("config"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	done := make(chan error, 1)
	events := make(chan struct{}, 1)
	go func() {
		done <- watch(ctx, dir, func() error {
			select {
			case events <- struct{}{}:
			default:
			}
			return nil
		}, ready)
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("watcher exited: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not become ready")
	}
	if _, err := os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	select {
	case <-events:
	case err := <-done:
		t.Fatalf("watcher exited: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("quasar.cfg close-read not observed")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("watcher cancellation: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watcher did not exit on cancellation")
	}
}

func TestBridgeRunningScansProc(t *testing.T) {
	proc := t.TempDir()
	mk := func(pid, exe string) {
		dir := filepath.Join(proc, pid)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(exe, filepath.Join(dir, "exe")); err != nil {
			t.Fatal(err)
		}
	}
	const odm = "/odm/bin/quasar-bridge"
	mk("12", "/system/bin/sh")
	mk("self", odm)
	if bridgeRunning(proc, odm) || bridgeRunning(proc, "") {
		t.Fatal("non-numeric or foreign entries must not count")
	}
	mk("345", odm+" (deleted)")
	if !bridgeRunning(proc, odm) || !bridgeRunning(proc, "") {
		t.Fatal("replaced-on-disk Bridge must still count")
	}
	proc2 := t.TempDir()
	proc = proc2
	mk("77", "/data/quasar-bridge/bin/quasar-bridge")
	if !bridgeRunning(proc2, "") {
		t.Fatal("any quasar-bridge must count without -bridge-exe")
	}
	if bridgeRunning(proc2, odm) {
		t.Fatal("pinned path must not match another location")
	}
	mk("78", "/data/local/tmp/quasar-bridge-old")
	if bridgeRunning(filepath.Join(proc2, "missing"), "") {
		t.Fatal("missing /proc must be false")
	}
}

func TestBridgeListening(t *testing.T) {
	head := "  sl  local_address rem_address   st tx_queue rx_queue\n"
	any8443 := head + "   0: 00000000:20FB 00000000:0000 0A 00000000:00000000\n"
	if bridgeListening([]byte(any8443)) {
		t.Fatal("0.0.0.0:8443 must not count; Guard wants loopback only")
	}
	lo := head + "   1: 0100007F:20FB 00000000:0000 0A 00000000:00000000\n"
	if !bridgeListening([]byte(lo)) {
		t.Fatal("127.0.0.1:8443 LISTEN not detected")
	}
	est := head + "   2: 0100007F:20FB 0100007F:D2A0 01 00000000:00000000\n"
	if bridgeListening([]byte(est)) {
		t.Fatal("ESTABLISHED must not count as LISTEN")
	}
}

func TestLoopbackSocket(t *testing.T) {
	if got := loopbackSocket(8443); got != "0100007F:20FB" {
		t.Fatalf("8443 -> %s", got)
	}
	if got := loopbackSocket(443); got != "0100007F:01BB" {
		t.Fatalf("443 -> %s", got)
	}
}

func TestDetectUID(t *testing.T) {
	if _, err := detectUID(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing directory must fail")
	}
	if os.Getuid() < 10000 {
		if _, err := detectUID(t.TempDir()); err == nil {
			t.Fatal("system-owned directory must not pass as an app UID")
		}
	}
}
