// Quasar Guard: keeps the Station's stock UniProxy URL and sends the SDK's
// connection to a local Quasar Bridge over TLS. It adds a local CA to the
// SDK's extracted CA bundle and redirects the SDK UID's TCP/443 to UniProxy
// addresses to 127.0.0.1:<port> with iptables.
//
// Based on Quasar Guard v0.2.0 (published here with the author's permission).
// This version detects the SDK UID, the DNS resolver and the Bridge process on
// the device instead of hard-coding them; see station-max/docs/GUARD-TLS-GUIDE.md.
// Verified on YNDX-0008, firmware 5000000921.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	base       = "/data/quasar-bridge"
	sdk        = "/data/data/com.yandex.io.sdk/files"
	caPath     = sdk + "/system/ca-certificates.crt"
	stockHash  = "9557fd7197c28132845d4db12e81e0775be8700e5804caf3df14bfc5db444bab"
	chain      = "QB_UNIPROXY"
	host       = "uniproxy.alice.yandex.net"
	sdkPackage = "com.yandex.io.sdk"
	bridgeName = "quasar-bridge"

	healthInterval       = 2 * time.Second
	firewallInterval     = time.Minute
	dnsInterval          = 3 * time.Hour
	dnsRetry             = 30 * time.Second
	ipRetention          = 12 * time.Hour
	commandTimeout       = 4 * time.Second
	cleanupTimeout       = 12 * time.Second
	bridgeGrace          = 15 * time.Second
	certificateGrace     = 20 * time.Second
	bootstrapLookupLimit = 3
)

// Device-specific settings. runMain fills them from flags or detects them on
// the device; the initial values only serve the tests.
var (
	sdkUID       = 10039
	bridgePort   = 8443
	bridgeSocket = loopbackSocket(8443)
	dnsAddress   = "127.0.0.1:53"
	bridgeExe    = "" // empty: any process whose executable is named quasar-bridge
)

// loopbackSocket is 127.0.0.1:<port> as written in /proc/net/tcp.
func loopbackSocket(port int) string {
	return fmt.Sprintf("0100007F:%04X", port)
}

type caState uint8

const (
	caUnknown caState = iota
	caOriginal
	caPatched
)

type guard struct {
	ca          *certificateBundle
	runIPTables func(context.Context, ...string) (string, error)
}

type certificateBundle struct {
	suffix       []byte
	originalHash string
}

func hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (c *certificateBundle) classify(b []byte) caState {
	if hash(b) == c.originalHash {
		return caOriginal
	}
	if len(b) > len(c.suffix) && bytes.HasSuffix(b, c.suffix) &&
		hash(b[:len(b)-len(c.suffix)]) == c.originalHash {
		return caPatched
	}
	return caUnknown
}

// Open the application directory and its system child without following
// symlinks at either of these final components. Use the returned descriptor
// for reads and writes, never reopen the CA by its path for content.
func openBundle(flags int) (*os.File, error) {
	root, err := syscall.Open(sdk, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open SDK files: %w", err)
	}
	defer syscall.Close(root)
	dir, err := syscall.Openat(root, "system", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open SDK system: %w", err)
	}
	defer syscall.Close(dir)
	fd, err := syscall.Openat(dir, "ca-certificates.crt", flags|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open SDK CA: %w", err)
	}
	f := os.NewFile(uintptr(fd), caPath)
	if f == nil {
		syscall.Close(fd)
		return nil, errors.New("wrap CA descriptor")
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("stat CA: %w", err)
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || int(sys.Uid) != sdkUID || sys.Nlink != 1 || !st.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("unexpected CA owner, type or hard links")
	}
	return f, nil
}

func (c *certificateBundle) state() (caState, error) {
	f, err := openBundle(syscall.O_RDONLY)
	if err != nil {
		return caUnknown, err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	if err != nil {
		return caUnknown, fmt.Errorf("read SDK CA: %w", err)
	}
	return c.classify(b), nil
}

// sameCurrentFile checks whether the descriptor still names the live bundle.
// This narrows, but cannot eliminate, races with writers in another process.
func sameCurrentFile(f *os.File, path string) error {
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(opened, current) {
		return errors.New("CA file replaced during update")
	}
	return nil
}

func readFromStart(f *os.File) ([]byte, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

// patchFile preserves the original inode and metadata. It is also usable
// with an ordinary temporary file in tests.
func (c *certificateBundle) patchFile(f *os.File, path string) (bool, error) {
	b, err := readFromStart(f)
	if err != nil {
		return false, fmt.Errorf("read CA: %w", err)
	}
	switch c.classify(b) {
	case caPatched:
		return false, nil
	case caOriginal:
	default:
		return false, errors.New("unexpected CA hash; no change")
	}
	if err := sameCurrentFile(f, path); err != nil {
		return false, fmt.Errorf("check CA before write: %w", err)
	}
	// Recheck contents just before writing. Do not overwrite a different
	// bundle if the SDK changed the original while we were reading it.
	current, err := readFromStart(f)
	if err != nil {
		return false, fmt.Errorf("recheck CA: %w", err)
	}
	if !bytes.Equal(b, current) {
		return false, errors.New("CA content changed before write")
	}
	n, err := f.WriteAt(c.suffix, int64(len(b)))
	if err != nil || n != len(c.suffix) {
		if err == nil {
			err = io.ErrShortWrite
		}
		// Best-effort rollback only if the same file still contains exactly
		// the original bytes and our incomplete suffix. Never truncate if it
		// has already been modified by somebody else.
		if n > 0 && n < len(c.suffix) {
			actual, readErr := readFromStart(f)
			expected := append(append([]byte(nil), b...), c.suffix[:n]...)
			if readErr == nil && bytes.Equal(actual, expected) && sameCurrentFile(f, path) == nil {
				if truncateErr := f.Truncate(int64(len(b))); truncateErr != nil {
					err = errors.Join(err, fmt.Errorf("rollback CA: %w", truncateErr))
				}
			}
		}
		return false, fmt.Errorf("append CA: %w", err)
	}
	actual, err := readFromStart(f)
	if err != nil {
		return false, fmt.Errorf("verify CA: %w", err)
	}
	if c.classify(actual) != caPatched {
		return false, errors.New("CA verification failed")
	}
	if err := sameCurrentFile(f, path); err != nil {
		return false, fmt.Errorf("check CA after write: %w", err)
	}
	return true, nil
}

func (c *certificateBundle) patch() error {
	f, err := openBundle(syscall.O_RDWR)
	if err != nil {
		return err
	}
	defer f.Close()
	changed, err := c.patchFile(f, caPath)
	if err == nil && changed {
		log.Print("Local CA added")
	}
	return err
}

// watch uses a nonblocking, pollable inotify descriptor. Closing it on
// cancellation unblocks os.File.Read; run waits for this goroutine to exit.
func watch(ctx context.Context, sdkDir string, patch func() error, ready chan<- struct{}) error {
	fd, err := syscall.InotifyInit1(syscall.IN_CLOEXEC | syscall.IN_NONBLOCK)
	if err != nil {
		return fmt.Errorf("init inotify: %w", err)
	}
	f := os.NewFile(uintptr(fd), "inotify")
	if f == nil {
		syscall.Close(fd)
		return errors.New("wrap inotify descriptor")
	}
	defer f.Close()
	stop := context.AfterFunc(ctx, func() { _ = f.Close() })
	defer stop()
	raw, err := f.SyscallConn()
	if err != nil {
		return fmt.Errorf("inotify raw connection: %w", err)
	}
	// Keep the descriptor alive during registration/removal, even when
	// the cancellation callback is closing it concurrently.
	addWatch := func(path string, mask uint32) (int, error) {
		var wd int
		var opErr error
		if err := raw.Control(func(fd uintptr) {
			wd, opErr = syscall.InotifyAddWatch(int(fd), path, mask)
		}); err != nil {
			return -1, err
		}
		return wd, opErr
	}
	removeWatch := func(wd int) error {
		var opErr error
		if err := raw.Control(func(fd uintptr) {
			_, opErr = syscall.InotifyRmWatch(int(fd), uint32(wd))
		}); err != nil {
			return err
		}
		return opErr
	}

	const parentMask = syscall.IN_CREATE | syscall.IN_MOVED_TO | syscall.IN_DELETE_SELF | syscall.IN_MOVE_SELF
	const systemMask = syscall.IN_CLOSE_NOWRITE | syscall.IN_DELETE_SELF | syscall.IN_MOVE_SELF
	const headerSize = syscall.SizeofInotifyEvent

	parent, err := addWatch(sdkDir, parentMask)
	if err != nil {
		return fmt.Errorf("watch SDK files: %w", err)
	}
	system := -1
	addSystem := func() error {
		wd, err := addWatch(filepath.Join(sdkDir, "system"), systemMask)
		if errors.Is(err, syscall.ENOENT) {
			// The parent watch is armed; a new system directory will
			// trigger another registration attempt.
			return nil
		}
		if err != nil {
			return fmt.Errorf("watch SDK system: %w", err)
		}
		if system >= 0 && system != wd {
			if err := removeWatch(system); err != nil && !errors.Is(err, syscall.EINVAL) {
				return fmt.Errorf("remove obsolete system watch: %w", err)
			}
		}
		system = wd
		return nil
	}
	if err := addSystem(); err != nil {
		return err
	}
	close(ready)
	log.Print("CA watcher armed")

	buf := make([]byte, 65536)
	for {
		if ctx.Err() != nil {
			return nil
		}
		n, err := f.Read(buf)
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if errors.Is(err, syscall.EAGAIN) {
			// Fallback if this descriptor was not registered with Go's
			// runtime poller. Still interruptible on shutdown.
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(10 * time.Millisecond):
				continue
			}
		}
		if err != nil {
			return fmt.Errorf("read inotify: %w", err)
		}
		for pos := 0; pos < n; {
			if ctx.Err() != nil {
				return nil
			}
			if n-pos < headerSize {
				return errors.New("truncated inotify header")
			}
			wd := int(int32(binary.LittleEndian.Uint32(buf[pos:])))
			mask := binary.LittleEndian.Uint32(buf[pos+4:])
			length := int(binary.LittleEndian.Uint32(buf[pos+12:]))
			if length < 0 || length > n-pos-headerSize {
				return errors.New("invalid inotify event length")
			}
			name := string(bytes.TrimRight(buf[pos+headerSize:pos+headerSize+length], "\x00"))
			pos += headerSize + length
			if mask&syscall.IN_Q_OVERFLOW != 0 {
				return errors.New("inotify overflow")
			}
			if wd == parent {
				if mask&(syscall.IN_DELETE_SELF|syscall.IN_MOVE_SELF|syscall.IN_IGNORED) != 0 {
					return errors.New("SDK files directory removed")
				}
				if name == "system" && mask&(syscall.IN_CREATE|syscall.IN_MOVED_TO) != 0 {
					if err := addSystem(); err != nil {
						return err
					}
				}
				continue
			}
			if wd != system {
				continue
			}
			if mask&(syscall.IN_DELETE_SELF|syscall.IN_MOVE_SELF|syscall.IN_IGNORED) != 0 {
				old := system
				system = -1
				if mask&syscall.IN_IGNORED == 0 {
					if err := removeWatch(old); err != nil && !errors.Is(err, syscall.EINVAL) {
						return fmt.Errorf("remove system watch: %w", err)
					}
				}
				if err := addSystem(); err != nil {
					return err
				}
				continue
			}
			// Preserve the exact event and timing used on the Station.
			if name == "quasar.cfg" && mask&syscall.IN_CLOSE_NOWRITE != 0 {
				if err := patch(); err != nil {
					log.Printf("CA patch skipped: %v", err)
				}
			}
		}
	}
}

func ipt(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/system/bin/iptables", append([]string{"-t", "nat"}, args...)...).CombinedOutput()
	if err != nil {
		if ctx.Err() != nil {
			err = errors.Join(err, ctx.Err())
		}
		return string(out), fmt.Errorf("iptables %v: %w: %s", args, err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func jumpArgs() []string {
	return []string{"-m", "owner", "--uid-owner", strconv.Itoa(sdkUID), "-p", "tcp", "--dport", "443", "-j", chain}
}

func redirectArgs(ip string) []string {
	return []string{"-d", ip + "/32", "-p", "tcp", "-j", "REDIRECT", "--to-ports", strconv.Itoa(bridgePort)}
}

// pairsEqual compares the simple option/value pairs of our own rules,
// allowing iptables -S to reorder option pairs and emit -m tcp.
func pairsEqual(actual, expected []string) bool {
	normalize := func(args []string) map[[2]string]int {
		if len(args)%2 != 0 {
			return nil
		}
		pairs := make(map[[2]string]int)
		for i := 0; i < len(args); i += 2 {
			key, value := args[i], args[i+1]
			if key == "-m" && value == "tcp" {
				continue
			}
			if key == "--uid-owner" && value == strconv.Itoa(sdkUID)+"-"+strconv.Itoa(sdkUID) {
				value = strconv.Itoa(sdkUID)
			}
			pairs[[2]string{key, value}]++
		}
		return pairs
	}
	a, b := normalize(actual), normalize(expected)
	if a == nil || b == nil || len(a) != len(b) {
		return false
	}
	for pair, count := range a {
		if b[pair] != count {
			return false
		}
	}
	return true
}

type natSnapshot struct {
	outputSeen     bool
	chainExists    bool
	jumps          [][]string
	rules          map[string][][]string
	unexpectedRule bool
	foreignJump    bool
}

func parseNAT(out string) natSnapshot {
	s := natSnapshot{rules: make(map[string][][]string)}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		if f[0] == "-P" && f[1] == "OUTPUT" && len(f) == 3 {
			s.outputSeen = true
		}
		if f[0] == "-N" && f[1] == chain {
			s.chainExists = true
		}
		if f[0] != "-A" {
			continue
		}
		args := f[2:]
		if f[1] == "OUTPUT" {
			if pairsEqual(args, jumpArgs()) {
				s.jumps = append(s.jumps, args)
			} else {
				for i := 0; i+1 < len(args); i++ {
					if (args[i] == "-j" || args[i] == "-g") && args[i+1] == chain {
						s.foreignJump = true
					}
				}
			}
		}
		if f[1] != chain {
			continue
		}
		s.chainExists = true
		var ip string
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-d" {
				ip = strings.TrimSuffix(args[i+1], "/32")
				break
			}
		}
		if net.ParseIP(ip).To4() != nil && pairsEqual(args, redirectArgs(ip)) {
			s.rules[ip] = append(s.rules[ip], args)
		} else {
			s.unexpectedRule = true
		}
	}
	return s
}

func (g *guard) snapshot(ctx context.Context) (natSnapshot, error) {
	out, err := g.runIPTables(ctx, "-S")
	if err != nil {
		return natSnapshot{}, err
	}
	s := parseNAT(out)
	if !s.outputSeen {
		return natSnapshot{}, errors.New("iptables listing missing OUTPUT policy")
	}
	return s, nil
}

// reconcileFirewall uses a successful table listing as evidence of presence
// or absence. A failed command is never treated as a missing rule.
func (g *guard) reconcileFirewall(ctx context.Context, ips map[string]time.Time, want bool) error {
	s, err := g.snapshot(ctx)
	if err != nil {
		return err
	}
	changed := false
	apply := func(args ...string) error {
		if _, err := g.runIPTables(ctx, args...); err != nil {
			return err
		}
		changed = true
		return nil
	}
	if want {
		if s.foreignJump || s.unexpectedRule {
			return errors.New("unexpected rules referencing or inside QB_UNIPROXY; refusing activation")
		}
		if !s.chainExists {
			if err := apply("-N", chain); err != nil {
				return err
			}
		}
		for ip := range ips {
			if len(s.rules[ip]) == 0 {
				if err := apply(append([]string{"-A", chain}, redirectArgs(ip)...)...); err != nil {
					return err
				}
			}
		}
		for ip, rules := range s.rules {
			keep := 0
			if _, ok := ips[ip]; ok {
				keep = 1
			}
			for _, args := range rules[keep:] {
				if err := apply(append([]string{"-D", chain}, args...)...); err != nil {
					return err
				}
			}
		}
		if len(s.jumps) == 0 {
			if err := apply(append([]string{"-I", "OUTPUT", "1"}, jumpArgs()...)...); err != nil {
				return err
			}
		}
	}
	keep := 0
	if want && len(s.jumps) > 0 {
		keep = 1
	}
	for _, args := range s.jumps[keep:] {
		if err := apply(append([]string{"-D", "OUTPUT"}, args...)...); err != nil {
			return err
		}
	}
	if changed {
		s, err = g.snapshot(ctx)
		if err != nil {
			return fmt.Errorf("verify firewall: %w", err)
		}
	}
	if s.foreignJump {
		return errors.New("foreign OUTPUT jump references QB_UNIPROXY")
	}
	if !want {
		if len(s.jumps) != 0 {
			return errors.New("redirect removal not confirmed")
		}
		return nil
	}
	if !s.chainExists || s.unexpectedRule || len(s.jumps) != 1 || len(s.rules) != len(ips) {
		return errors.New("firewall activation not verified")
	}
	for ip := range ips {
		if len(s.rules[ip]) != 1 {
			return fmt.Errorf("redirect for %s not verified", ip)
		}
	}
	return nil
}

func firewallDue(now, next time.Time, known, active, want, dirty bool) bool {
	return !known || active != want || (want && dirty) || !now.Before(next)
}

func resolve(ctx context.Context) ([]net.IP, error) {
	r := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, dnsAddress)
		},
	}
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	return r.LookupIP(ctx, "ip4", host+".")
}

// bridgeRunning reports whether a process runs the Bridge binary. Bridge may
// be started by any supervisor without a pid file, so scan /proc. With an
// empty exePath any executable named quasar-bridge counts. A binary replaced
// on disk while running shows as "<path> (deleted)"; it is still the Bridge.
func bridgeRunning(procRoot, exePath string) bool {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		exe, err := os.Readlink(filepath.Join(procRoot, e.Name(), "exe"))
		if err != nil {
			continue
		}
		exe = strings.TrimSuffix(exe, " (deleted)")
		if exePath == "" && filepath.Base(exe) == bridgeName || exePath != "" && exe == exePath {
			return true
		}
	}
	return false
}

// bridgeListening reports a LISTEN socket on 127.0.0.1:8443 in /proc/net/tcp.
func bridgeListening(tcp []byte) bool {
	for _, line := range strings.Split(string(tcp), "\n") {
		f := strings.Fields(line)
		if len(f) > 3 && f[1] == bridgeSocket && f[3] == "0A" {
			return true
		}
	}
	return false
}

func bridgeReady() bool {
	if !bridgeRunning("/proc", bridgeExe) {
		return false
	}
	b, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		return false
	}
	return bridgeListening(b)
}

func sdkPIDs(ctx context.Context) ([]int, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/system/bin/pidof", sdkPackage).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("pidof SDK: %w: %s", err, strings.TrimSpace(string(out)))
	}
	var pids []int
	for _, s := range strings.Fields(string(out)) {
		p, err := strconv.Atoi(s)
		if err != nil || p <= 1 {
			return nil, fmt.Errorf("unexpected SDK PID %q", s)
		}
		pids = append(pids, p)
	}
	if len(pids) == 0 {
		return nil, errors.New("no SDK PID yet")
	}
	return pids, nil
}

type bootState uint8

const (
	bootNew bootState = iota
	bootAttempted
	bootDone
)

func markerState(old, id []byte) bootState {
	if bytes.Equal(old, id) {
		return bootDone // legacy and current successful marker
	}
	if bytes.Equal(old, append(append([]byte(nil), id...), []byte("attempted\n")...)) {
		return bootAttempted
	}
	return bootNew
}

// Write the marker atomically so a process crash cannot leave half a boot ID.
func writeMarker(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".guard-bootid-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// bootstrapOnce returns terminal=true when another SIGKILL attempt is unsafe
// or unnecessary. Failed PID discovery can be retried without signaling.
func bootstrapOnce(ctx context.Context) (bool, error) {
	id, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return false, fmt.Errorf("read boot ID: %w", err)
	}
	marker := base + "/run/guard.bootid"
	old, err := os.ReadFile(marker)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("read boot marker: %w", err)
	}
	switch markerState(old, id) {
	case bootDone:
		return true, nil
	case bootAttempted:
		return true, errors.New("SDK restart already attempted this boot; not repeating")
	}
	pids, err := sdkPIDs(ctx)
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return true, err
	}
	attempt := append(append([]byte(nil), id...), []byte("attempted\n")...)
	if err := writeMarker(marker, attempt); err != nil {
		return false, fmt.Errorf("record SDK restart attempt: %w", err)
	}
	var signalErr error
	for _, p := range pids {
		if err := ctx.Err(); err != nil {
			return true, err
		}
		err := syscall.Kill(p, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			log.Printf("SDK PID %d exited before restart", p)
			continue
		}
		if err != nil {
			signalErr = errors.Join(signalErr, fmt.Errorf("signal SDK PID %d: %w", p, err))
			continue
		}
		log.Printf("Boot SDK restart: %d", p)
	}
	if signalErr != nil {
		return true, signalErr
	}
	if err := writeMarker(marker, id); err != nil {
		return true, fmt.Errorf("record completed SDK signal: %w", err)
	}
	return true, nil
}

func (g *guard) run(ctx context.Context, boot bool) (runErr error) {
	watchCtx, cancelWatch := context.WithCancel(ctx)
	ready := make(chan struct{})
	watchErr := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchErr <- watch(watchCtx, sdk, g.ca.patch, ready)
	}()
	defer func() {
		cancelWatch()
		<-done
		cleanupCtx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		if err := g.reconcileFirewall(cleanupCtx, nil, false); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("disable redirect on exit: %w", err))
		}
	}()
	select {
	case <-ready:
	case err := <-watchErr:
		return err
	case <-ctx.Done():
		return nil
	}

	ips := make(map[string]time.Time)
	if snapshot, err := g.snapshot(ctx); err == nil {
		for ip := range snapshot.rules {
			ips[ip] = time.Now().Add(ipRetention)
		}
	} else {
		log.Printf("Read existing firewall: %v", err)
	}
	var dnsDue, firewallCheckDue, notReadySince, unpatchedSince time.Time
	var active, firewallKnown bool
	var lastCAError string
	bootPending := boot
	bootLookups := 0
	ticker := time.NewTicker(healthInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-watchErr:
			return err
		default:
		}
		now := time.Now()
		dirty := false
		bridgeOKNow := bridgeReady()
		if bridgeOKNow {
			notReadySince = time.Time{}
			if !now.Before(dnsDue) {
				ans, err := resolve(ctx)
				if err != nil || len(ans) == 0 {
					log.Printf("DNS lookup failed: %v", err)
					dnsDue = now.Add(dnsRetry)
				} else {
					for _, ip := range ans {
						if v := ip.To4(); v != nil && v.IsGlobalUnicast() && !v.IsPrivate() {
							key := v.String()
							if _, exists := ips[key]; !exists {
								dirty = true
							}
							ips[key] = now.Add(ipRetention)
						}
					}
					dnsDue = now.Add(dnsInterval)
				}
			}
		} else if notReadySince.IsZero() {
			notReadySince = now
		}
		for ip, until := range ips {
			if !now.Before(until) {
				delete(ips, ip)
				dirty = true
			}
		}

		s, err := g.ca.state()
		if err != nil {
			if err.Error() != lastCAError {
				log.Printf("Read CA state: %v", err)
				lastCAError = err.Error()
			}
		} else {
			lastCAError = ""
		}
		if s == caPatched {
			unpatchedSince = time.Time{}
		} else if unpatchedSince.IsZero() {
			unpatchedSince = now
		}
		// Keep the original, experimentally verified grace periods.
		caOK := s == caPatched || ((s == caOriginal || active) && !unpatchedSince.IsZero() && now.Sub(unpatchedSince) < certificateGrace)
		bridgeOK := notReadySince.IsZero() || (active && now.Sub(notReadySince) < bridgeGrace)
		want := len(ips) > 0 && caOK && bridgeOK

		if firewallDue(now, firewallCheckDue, firewallKnown, active, want, dirty) {
			err := g.reconcileFirewall(ctx, ips, want)
			if err != nil {
				log.Printf("Firewall reconciliation failed: %v", err)
				firewallKnown = false
				// Attempt fail-open immediately; confirm success rather than
				// claiming redirect disabled when the command failed.
				if want && ctx.Err() == nil {
					if offErr := g.reconcileFirewall(ctx, nil, false); offErr != nil {
						log.Printf("Unable to confirm redirect disabled: %v", offErr)
					} else {
						active, firewallKnown = false, true
						log.Print("Redirect active=false")
					}
				}
			} else {
				if !firewallKnown || active != want {
					log.Printf("Redirect active=%v", want)
				}
				active, firewallKnown = want, true
				firewallCheckDue = time.Now().Add(firewallInterval)
			}
		}
		if active && firewallKnown && bootPending && bridgeReady() && s != caUnknown {
			terminal, err := bootstrapOnce(ctx)
			if err != nil {
				log.Printf("Boot SDK restart: %v", err)
			}
			if terminal {
				bootPending = false
				if err == nil {
					unpatchedSince = time.Now()
				}
			} else {
				bootLookups++
				if bootLookups >= bootstrapLookupLimit {
					bootPending = false
					log.Print("Boot SDK restart prerequisites failed; no further attempts in this process")
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-watchErr:
			return err
		case <-ticker.C:
		}
	}
}

// detectUID returns the owner of the SDK files directory: the application UID.
func detectUID(dir string) (int, error) {
	st, err := os.Stat(dir)
	if err != nil {
		return 0, err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || sys.Uid < 10000 {
		return 0, fmt.Errorf("unexpected owner of %s", dir)
	}
	return int(sys.Uid), nil
}

// detectDNS asks Android for the first resolver of the active network.
func detectDNS() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()
	for _, prop := range []string{"net.dns1", "net.dns2"} {
		out, err := exec.CommandContext(ctx, "/system/bin/getprop", prop).Output()
		if err != nil {
			continue
		}
		ip := net.ParseIP(strings.TrimSpace(string(out)))
		if ip != nil && ip.To4() != nil && !ip.IsUnspecified() {
			return net.JoinHostPort(ip.String(), "53"), nil
		}
	}
	return "", errors.New("no IPv4 resolver in net.dns1/net.dns2; pass -dns")
}

func runMain() error {
	boot := flag.Bool("bootstrap", false, "restart SDK once per boot after guard is ready")
	uid := flag.Int("uid", 0, "SDK application UID (0: owner of "+sdk+")")
	dns := flag.String("dns", "", "resolver for "+host+" as ip:port (empty: Android net.dns1); must return real Yandex addresses")
	exe := flag.String("bridge-exe", "", "Bridge executable path (empty: any process named "+bridgeName+")")
	port := flag.Int("port", 8443, "Bridge TLS port on 127.0.0.1")
	check := flag.Bool("check", false, "print detected settings and state, change nothing, exit")
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	if *uid == 0 {
		detected, err := detectUID(sdk)
		if err != nil {
			return fmt.Errorf("detect SDK UID: %w", err)
		}
		*uid = detected
	}
	if *dns == "" {
		detected, err := detectDNS()
		if err != nil {
			return fmt.Errorf("detect DNS: %w", err)
		}
		*dns = detected
	}
	if *port <= 0 || *port > 65535 {
		return errors.New("invalid -port")
	}
	sdkUID, dnsAddress, bridgeExe, bridgePort, bridgeSocket = *uid, *dns, *exe, *port, loopbackSocket(*port)
	shownExe := bridgeExe
	if shownExe == "" {
		shownExe = "any " + bridgeName
	}
	log.Printf("Settings: uid=%d dns=%s bridge=%s port=%d", sdkUID, dnsAddress, shownExe, bridgePort)
	ca, err := os.ReadFile(base + "/certs/ca.crt")
	if err != nil {
		return fmt.Errorf("read local CA: %w", err)
	}
	// Keep the existing validation policy; full X.509 validation is outside
	// the scope of this revision.
	if !bytes.Contains(ca, []byte("-----BEGIN CERTIFICATE-----")) {
		return errors.New("invalid CA PEM")
	}
	bundle := &certificateBundle{suffix: append([]byte("\n"), ca...), originalHash: stockHash}
	if *check {
		return printCheck(bundle)
	}
	if err := os.MkdirAll(base+"/run", 0700); err != nil {
		return fmt.Errorf("create run directory: %w", err)
	}
	f, err := os.OpenFile(base+"/run/guard.pid", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return fmt.Errorf("open PID file: %w", err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("lock PID file (another Guard may be running): %w", err)
	}
	if err := f.Truncate(0); err != nil {
		return fmt.Errorf("truncate PID file: %w", err)
	}
	if _, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err != nil {
		return fmt.Errorf("write PID file: %w", err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	g := &guard{
		ca:          bundle,
		runIPTables: ipt,
	}
	return g.run(ctx, *boot)
}

// printCheck reports what Guard would work with, without touching the CA
// bundle, iptables or the SDK. Safe to run next to a running Guard.
func printCheck(c *certificateBundle) error {
	ok := true
	fmt.Printf("SDK UID:        %d\n", sdkUID)
	ips, err := resolve(context.Background())
	if err != nil || len(ips) == 0 {
		ok = false
		fmt.Printf("DNS %s: FAIL %v\n", dnsAddress, err)
	} else {
		fmt.Printf("DNS %s: %s -> %v\n", dnsAddress, host, ips)
		for _, ip := range ips {
			if v := ip.To4(); v != nil && (v.IsPrivate() || v.IsLoopback()) {
				ok = false
				fmt.Printf("  WARN: %s is not a public address; the resolver must return real Yandex addresses\n", v)
			}
		}
	}
	running := bridgeRunning("/proc", bridgeExe)
	tcp, _ := os.ReadFile("/proc/net/tcp")
	listening := bridgeListening(tcp)
	fmt.Printf("Bridge process: %v\nBridge 127.0.0.1:%d LISTEN: %v\n", running, bridgePort, listening)
	if !running || !listening {
		ok = false
	}
	state, err := c.state()
	switch {
	case err != nil:
		ok = false
		fmt.Printf("SDK CA bundle:  FAIL %v\n", err)
	case state == caOriginal:
		fmt.Println("SDK CA bundle:  stock (hash matches), local CA not added yet")
	case state == caPatched:
		fmt.Println("SDK CA bundle:  stock + local CA")
	default:
		ok = false
		fmt.Println("SDK CA bundle:  UNKNOWN hash; Guard will not touch it (different firmware/SDK?)")
	}
	if !ok {
		return errors.New("check found problems")
	}
	fmt.Println("OK")
	return nil
}

func main() {
	if err := runMain(); err != nil {
		log.Fatal(err)
	}
}
