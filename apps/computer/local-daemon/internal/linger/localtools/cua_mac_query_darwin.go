//go:build darwin

package localtools

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/process"
)

// macCGQuerySwiftSource holds the standalone CoreGraphics / AppKit / Foundation
// query helper compiled once into the user cache directory when no compatible
// LingerWindowShare.app helper binary is adjacent to the executable.
//
//go:embed mac_cg_query_darwin.swift
var macCGQuerySwiftSource string

const (
	macCGQueryProtocol           = "linger-cg-query-v1"
	macCGQueryDesktopTakeoverCap = "desktop_takeover_v1"
	macHelperCompileTimeout      = 15 * time.Second
	macHelperXcodeTimeout        = 2 * time.Second
	macHelperMaxBinaryRead       = 32 << 20
	macHelperScannerInitSize     = 64 * 1024
	macHelperScannerMaxSize      = 4 * 1024 * 1024
)

var (
	errMacQueryHelperClosed           = errors.New("macos query helper closed")
	errMacQueryHelperUnavailable      = errors.New("macos query helper unavailable")
	errMacQueryHelperBadBanner        = errors.New("macos query helper invalid ready banner")
	errMacQueryHelperHandshakeTimeout = errors.New("macos query helper handshake timed out")
	errMacQueryUnsupportedOp          = errors.New("macos query helper unsupported op")

	macQueryHelperLookupTimeout   = macLookupTimeout
	macQueryHelperHandshakeBudget = 2 * time.Second
	macQueryDiscoverBundledHelper = discoverWindowShareHelper
	macQueryCacheRoot             = os.UserCacheDir
	macQuerySwiftcPath            = "/usr/bin/swiftc"
	macQueryXcodeSelectPath       = "/usr/bin/xcode-select"
)

type macDeveloperToolchain struct {
	swiftcPath string
	sdkPath    string
}

type macCGQueryReply struct {
	ok     bool
	result json.RawMessage
	errMsg string
	err    error
}

type macCGQueryProcess struct {
	binPath      string
	bundled      bool
	captureFrame bool
	cmd          *exec.Cmd
	closeOnce    sync.Once
	writeMu      sync.Mutex
	stdin        io.WriteCloser

	mu           sync.Mutex
	closed       bool
	capabilities map[string]bool
	pending      map[uint64]chan macCGQueryReply

	nextID atomic.Uint64
	done   chan struct{}
}

func startMacCGQueryProcess(ctx context.Context, binPath string, handshakeTimeout time.Duration) (*macCGQueryProcess, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	cmd := exec.Command(binPath, "--query-daemon")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}
	proc := &macCGQueryProcess{
		binPath: binPath,
		cmd:     cmd,
		stdin:   stdin,
		pending: map[uint64]chan macCGQueryReply{},
		done:    make(chan struct{}),
	}
	readyCh := make(chan error, 1)
	go proc.readLoop(stdout, readyCh)

	timer := time.NewTimer(handshakeTimeout)
	defer timer.Stop()
	select {
	case err := <-readyCh:
		if err != nil {
			proc.close()
			<-proc.done
			return nil, err
		}
		return proc, nil
	case <-ctx.Done():
		proc.close()
		<-proc.done
		return nil, ctx.Err()
	case <-timer.C:
		proc.close()
		<-proc.done
		return nil, errMacQueryHelperHandshakeTimeout
	}
}

func (p *macCGQueryProcess) readLoop(stdout io.Reader, readyCh chan<- error) {
	defer func() {
		p.close()
		_ = p.cmd.Wait()
		close(p.done)
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, macHelperScannerInitSize), macHelperScannerMaxSize)
	if !scanner.Scan() {
		readyCh <- errMacQueryHelperBadBanner
		return
	}
	var banner struct {
		Ready        string   `json:"ready"`
		Capabilities []string `json:"capabilities"`
	}
	if err := json.Unmarshal(scanner.Bytes(), &banner); err != nil || banner.Ready != macCGQueryProtocol {
		readyCh <- errMacQueryHelperBadBanner
		return
	}
	if len(banner.Capabilities) > 0 {
		caps := make(map[string]bool, len(banner.Capabilities))
		for _, capName := range banner.Capabilities {
			if capName = strings.TrimSpace(capName); capName != "" {
				caps[capName] = true
			}
		}
		p.mu.Lock()
		p.capabilities = caps
		p.mu.Unlock()
	}
	readyCh <- nil

	for scanner.Scan() {
		var envelope struct {
			ID     uint64          `json:"id"`
			OK     bool            `json:"ok"`
			Result json.RawMessage `json:"result"`
			Error  string          `json:"error"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &envelope); err != nil || envelope.ID == 0 {
			continue
		}
		p.mu.Lock()
		ch, ok := p.pending[envelope.ID]
		if ok {
			delete(p.pending, envelope.ID)
		}
		p.mu.Unlock()
		if ok {
			ch <- macCGQueryReply{
				ok:     envelope.OK,
				result: append(json.RawMessage(nil), envelope.Result...),
				errMsg: envelope.Error,
			}
		}
	}
}

func (p *macCGQueryProcess) failAllPending(err error) {
	p.mu.Lock()
	p.closed = true
	pending := p.pending
	p.pending = map[uint64]chan macCGQueryReply{}
	p.mu.Unlock()
	for _, ch := range pending {
		ch <- macCGQueryReply{err: err}
	}
}

func (p *macCGQueryProcess) supportsCapability(name string) bool {
	if p == nil || name == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.closed && p.capabilities[name]
}

func (p *macCGQueryProcess) clearCapability(name string) {
	if p == nil || name == "" {
		return
	}
	p.mu.Lock()
	delete(p.capabilities, name)
	p.mu.Unlock()
}

func (p *macCGQueryProcess) isClosed() bool {
	if p == nil {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed
}

func (p *macCGQueryProcess) close() {
	if p == nil {
		return
	}
	p.closeOnce.Do(func() {
		p.failAllPending(errMacQueryHelperClosed)
		if p.cmd != nil && p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		p.writeMu.Lock()
		stdin := p.stdin
		p.stdin = nil
		p.writeMu.Unlock()
		if stdin != nil {
			_ = stdin.Close()
		}
	})
}

func (p *macCGQueryProcess) call(ctx context.Context, payload map[string]any) (json.RawMessage, error) {
	id := p.nextID.Add(1)
	req := make(map[string]any, len(payload)+1)
	maps.Copy(req, payload)
	req["id"] = id
	encoded, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	encoded = append(encoded, '\n')

	replyCh := make(chan macCGQueryReply, 1)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errMacQueryHelperClosed
	}
	p.pending[id] = replyCh
	p.mu.Unlock()

	p.writeMu.Lock()
	stdin := p.stdin
	var writeErr error
	if stdin == nil {
		writeErr = errMacQueryHelperClosed
	} else {
		_, writeErr = stdin.Write(encoded)
	}
	p.writeMu.Unlock()
	if writeErr != nil {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return nil, errMacQueryHelperClosed
	}

	select {
	case reply := <-replyCh:
		if reply.err != nil {
			return nil, reply.err
		}
		if !reply.ok {
			if reply.errMsg == "unsupported_op" {
				if opName, _ := payload["op"].(string); opName == "hid_idle_seconds" || opName == "window_input_probe" || opName == "window_bring_to_front" || opName == "window_inject_input" {
					p.clearCapability(macCGQueryDesktopTakeoverCap)
				}
				return nil, fmt.Errorf("macos query helper error: %s: %w: %w", reply.errMsg, errMacQueryUnsupportedOp, errNotSent)
			}
			if reply.errMsg != "" {
				return nil, fmt.Errorf("macos query helper error: %s", reply.errMsg)
			}
			return nil, errors.New("macos query helper failed")
		}
		return reply.result, nil
	case <-ctx.Done():
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
		return nil, ctx.Err()
	}
}

type macStartFlight struct {
	done   chan struct{}
	proc   *macCGQueryProcess
	reused bool
	err    error
}

type macBinaryCapabilities struct {
	queryDaemon     bool
	desktopTakeover bool
	captureFrame    bool
}

type macCGQueryClient struct {
	startMu   sync.Mutex
	compileMu sync.Mutex

	mu               sync.Mutex
	bgCtx            context.Context
	bgCancel         context.CancelFunc
	flight           *macStartFlight
	proc             *macCGQueryProcess
	rejectedBundled  map[string]bool
	rejectedCompiled map[string]bool
	bundledCaps      map[string]macBinaryCapabilities
	devToolsChecked  bool
	devTools         macDeveloperToolchain
}

var defaultMacCGQueryClient = &macCGQueryClient{}

func macQueryCompiledFallbackAvailable(ctx context.Context) bool {
	if defaultMacCGQueryClient.isCompiledRejected(embeddedQueryBinaryDigest()) {
		return false
	}
	swiftc := macQuerySwiftcPath
	if swiftc == "" {
		return false
	}
	if swiftc == "/usr/bin/swiftc" {
		_, ok := defaultMacCGQueryClient.resolveDeveloperToolchain(ctx)
		return ok
	}
	info, err := os.Stat(swiftc)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

func macQueryNativeExpected(ctx context.Context) bool {
	if bundled := strings.TrimSpace(macQueryDiscoverBundledHelper()); bundled != "" {
		if key, ok := bundledCandidateKey(bundled); ok && !defaultMacCGQueryClient.isBundledRejected(key) && defaultMacCGQueryClient.bundledCapabilities(bundled, key).queryDaemon {
			return true
		}
	}
	return macQueryCompiledFallbackAvailable(ctx)
}

// macQueryDesktopTakeoverSupported reports whether a bundled
// LingerWindowShare.app helper is available and supports both ScreenCaptureKit
// capture_frame and desktop window takeover operations (window_input_probe,
// window_bring_to_front, window_inject_input). Because the compiled
// mac_cg_query_darwin.swift fallback deliberately omits ScreenCaptureKit, this
// never falls back to macQueryCompiledFallbackAvailable and fails closed to
// false whenever no capture-capable bundled helper is present (including mixed
// V2 2+1 hot-updates with older Desktop Shells).
func macQueryDesktopTakeoverSupported(_ context.Context) bool {
	defaultMacCGQueryClient.mu.Lock()
	proc := defaultMacCGQueryClient.proc
	defaultMacCGQueryClient.mu.Unlock()
	if proc != nil && !proc.isClosed() {
		return proc.bundled && proc.captureFrame && proc.supportsCapability(macCGQueryDesktopTakeoverCap)
	}
	if bundled := strings.TrimSpace(macQueryDiscoverBundledHelper()); bundled != "" {
		if key, ok := bundledCandidateKey(bundled); ok && !defaultMacCGQueryClient.isBundledRejected(key) {
			caps := defaultMacCGQueryClient.bundledCapabilities(bundled, key)
			return caps.queryDaemon && caps.desktopTakeover && caps.captureFrame
		}
	}
	return false
}

func macQueryHelperActive() bool {
	defaultMacCGQueryClient.mu.Lock()
	proc := defaultMacCGQueryClient.proc
	defaultMacCGQueryClient.mu.Unlock()
	return proc != nil && !proc.isClosed()
}

func closeMacQueryHelper() {
	defaultMacCGQueryClient.closeProcess()
}

func resetMacQueryHelperForTest() {
	defaultMacCGQueryClient.closeAndReset()
}

// backgroundContextLocked returns an active client-scoped context for helper
// startup. Caller must hold c.mu.
func (c *macCGQueryClient) backgroundContextLocked() context.Context {
	if c.bgCtx == nil || c.bgCtx.Err() != nil {
		c.bgCtx, c.bgCancel = context.WithCancel(context.Background())
	}
	return c.bgCtx
}

func (c *macCGQueryClient) isBundledRejected(key string) bool {
	c.mu.Lock()
	rejected := c.rejectedBundled[key]
	c.mu.Unlock()
	return rejected
}

func (c *macCGQueryClient) markBundledRejected(key string) {
	c.mu.Lock()
	if c.rejectedBundled == nil {
		c.rejectedBundled = map[string]bool{}
	}
	c.rejectedBundled[key] = true
	c.mu.Unlock()
}

func (c *macCGQueryClient) isCompiledRejected(digest string) bool {
	c.mu.Lock()
	rejected := c.rejectedCompiled[digest]
	c.mu.Unlock()
	return rejected
}

func (c *macCGQueryClient) markCompiledRejected(digest string) {
	c.mu.Lock()
	if c.rejectedCompiled == nil {
		c.rejectedCompiled = map[string]bool{}
	}
	c.rejectedCompiled[digest] = true
	c.mu.Unlock()
}

func (c *macCGQueryClient) closeProcess() {
	c.mu.Lock()
	cancel := c.bgCancel
	flight := c.flight
	c.bgCtx, c.bgCancel = nil, nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if flight != nil {
		<-flight.done
	}

	c.startMu.Lock()
	defer c.startMu.Unlock()
	c.mu.Lock()
	proc := c.proc
	c.proc = nil
	c.mu.Unlock()
	if proc != nil {
		proc.close()
		<-proc.done
	}
}

func (c *macCGQueryClient) closeAndReset() {
	c.closeProcess()
	c.mu.Lock()
	c.rejectedBundled = nil
	c.rejectedCompiled = nil
	c.bundledCaps = nil
	c.devToolsChecked = false
	c.devTools = macDeveloperToolchain{}
	c.mu.Unlock()
}

func (c *macCGQueryClient) evictAndClose(proc *macCGQueryProcess) {
	if proc == nil {
		return
	}
	c.mu.Lock()
	if c.proc == proc {
		c.proc = nil
	}
	c.mu.Unlock()
	proc.close()
}

func bundledCandidateKey(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return "", false
	}
	return fmt.Sprintf("%s:%d:%d", path, info.Size(), info.ModTime().UnixNano()), true
}

func isMachOBinary(data []byte) bool {
	if len(data) < 4 {
		return false
	}
	magic := binary.BigEndian.Uint32(data[:4])
	switch magic {
	case 0xcffaedfe, 0xfeedfacf, 0xcefaedfe, 0xfeedface, 0xcafebabe, 0xbebafeca:
		return true
	default:
		return false
	}
}

// inspectMacHelperBinary reads a bundled helper binary (or test script) once
// and reports whether it supports `--query-daemon` and desktop takeover ops.
// Older Mach-O LingerWindowShare binaries built before `--query-daemon` or
// desktop takeover existed fail closed instead of advertising broken ops.
func inspectMacHelperBinary(path string) macBinaryCapabilities {
	f, err := os.Open(path)
	if err != nil {
		return macBinaryCapabilities{}
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, macHelperMaxBinaryRead))
	if err != nil || len(data) == 0 {
		return macBinaryCapabilities{}
	}
	if isMachOBinary(data) {
		queryDaemon := bytes.Contains(data, []byte(macCGQueryProtocol))
		return macBinaryCapabilities{
			queryDaemon:     queryDaemon,
			desktopTakeover: queryDaemon && bytes.Contains(data, []byte("window_inject_input")),
			captureFrame:    bytes.Contains(data, []byte(windowShareCaptureFrameMarker)),
		}
	}
	return macBinaryCapabilities{
		queryDaemon: true,
		desktopTakeover: bytes.Contains(data, []byte(macCGQueryDesktopTakeoverCap)) ||
			bytes.Contains(data, []byte("window_inject_input")),
		captureFrame: bytes.Contains(data, []byte(windowShareCaptureFrameMarker)),
	}
}

func (c *macCGQueryClient) bundledCapabilities(path, key string) macBinaryCapabilities {
	c.mu.Lock()
	if caps, ok := c.bundledCaps[key]; ok {
		c.mu.Unlock()
		return caps
	}
	c.mu.Unlock()

	caps := inspectMacHelperBinary(path)

	c.mu.Lock()
	if c.bundledCaps == nil {
		c.bundledCaps = map[string]macBinaryCapabilities{}
	}
	c.bundledCaps[key] = caps
	c.mu.Unlock()
	return caps
}

func binarySupportsQueryDaemon(path string) bool {
	return inspectMacHelperBinary(path).queryDaemon
}

func binarySupportsMode(path, marker string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, macHelperMaxBinaryRead))
	if err != nil || len(data) == 0 {
		return false
	}
	if isMachOBinary(data) {
		return bytes.Contains(data, []byte(marker))
	}
	return true
}

func validOwnedExecutableFile(path string) bool {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid != uint32(os.Getuid()) || stat.Nlink != 1 {
		return false
	}
	return info.Mode().Perm() == 0o700
}

func resolveToolchainPathsInDevDir(devDir string) (macDeveloperToolchain, bool) {
	if devDir == "" {
		return macDeveloperToolchain{}, false
	}
	compilerCandidates := []string{
		filepath.Join(devDir, "usr", "bin", "swiftc"),
		filepath.Join(devDir, "Toolchains", "XcodeDefault.xctoolchain", "usr", "bin", "swiftc"),
	}
	var resolvedSwiftc string
	for _, candidate := range compilerCandidates {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			resolvedSwiftc = candidate
			break
		}
	}
	if resolvedSwiftc == "" {
		return macDeveloperToolchain{}, false
	}

	sdkCandidates := []string{
		filepath.Join(devDir, "SDKs", "MacOSX.sdk"),
		filepath.Join(devDir, "Platforms", "MacOSX.platform", "Developer", "SDKs", "MacOSX.sdk"),
	}
	var resolvedSDK string
	for _, candidate := range sdkCandidates {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			resolvedSDK = candidate
			break
		}
	}
	if resolvedSDK == "" {
		return macDeveloperToolchain{}, false
	}
	return macDeveloperToolchain{swiftcPath: resolvedSwiftc, sdkPath: resolvedSDK}, true
}

// resolveDeveloperToolchain resolves the real toolchain swiftc binary and
// MacOSX.sdk directory from `xcode-select -p` using a bounded background
// timeout so short caller deadlines cannot poison the cached result and
// `/usr/bin/swiftc`'s libxcselect GUI shim is never invoked.
func (c *macCGQueryClient) resolveDeveloperToolchain(bgCtx context.Context) (macDeveloperToolchain, bool) {
	c.mu.Lock()
	if c.devToolsChecked {
		tc := c.devTools
		c.mu.Unlock()
		return tc, tc.swiftcPath != "" && tc.sdkPath != ""
	}
	c.mu.Unlock()

	if bgCtx == nil {
		bgCtx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(bgCtx, macHelperXcodeTimeout)
	defer cancel()
	out, err := exec.CommandContext(probeCtx, macQueryXcodeSelectPath, "-p").Output()
	if err != nil && (probeCtx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return macDeveloperToolchain{}, false
	}

	var resolved macDeveloperToolchain
	if err == nil {
		resolved, _ = resolveToolchainPathsInDevDir(strings.TrimSpace(string(out)))
	}

	c.mu.Lock()
	c.devToolsChecked = true
	c.devTools = resolved
	c.mu.Unlock()
	return resolved, resolved.swiftcPath != "" && resolved.sdkPath != ""
}

func embeddedQueryBinaryDigest() string {
	sum := sha256.Sum256([]byte(macCGQuerySwiftSource + "\x00" + runtime.GOARCH))
	return hex.EncodeToString(sum[:])
}

func (c *macCGQueryClient) ensureCompiledHelper(bgCtx context.Context) (string, error) {
	c.compileMu.Lock()
	defer c.compileMu.Unlock()

	digest := embeddedQueryBinaryDigest()
	if c.isCompiledRejected(digest) {
		return "", errMacQueryHelperUnavailable
	}

	cacheBase, err := macQueryCacheRoot()
	if err != nil || strings.TrimSpace(cacheBase) == "" {
		return "", errMacQueryHelperUnavailable
	}
	cacheDir := filepath.Join(cacheBase, "linger")
	if err := privatefs.EnsureDir(cacheDir); err != nil {
		return "", errMacQueryHelperUnavailable
	}

	binName := "mac-cg-query-" + digest
	binPath := filepath.Join(cacheDir, binName)
	if validOwnedExecutableFile(binPath) {
		return binPath, nil
	}
	_ = os.Remove(binPath)

	swiftc := macQuerySwiftcPath
	if swiftc == "" {
		return "", errMacQueryHelperUnavailable
	}
	var compileArgs []string
	if swiftc == "/usr/bin/swiftc" {
		tc, ok := c.resolveDeveloperToolchain(bgCtx)
		if !ok {
			return "", errMacQueryHelperUnavailable
		}
		swiftc = tc.swiftcPath
		compileArgs = append(compileArgs, "-sdk", tc.sdkPath)
	} else {
		if info, statErr := os.Stat(swiftc); statErr != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return "", errMacQueryHelperUnavailable
		}
	}

	srcFile, err := os.CreateTemp(cacheDir, ".mac-cg-query-src-*.swift")
	if err != nil {
		return "", err
	}
	srcPath := srcFile.Name()
	defer os.Remove(srcPath)
	if _, err := srcFile.WriteString(macCGQuerySwiftSource); err != nil {
		_ = srcFile.Close()
		return "", err
	}
	if err := srcFile.Close(); err != nil {
		return "", err
	}

	tmpBinFile, err := os.CreateTemp(cacheDir, ".mac-cg-query-bin-*")
	if err != nil {
		return "", err
	}
	tmpBinPath := tmpBinFile.Name()
	_ = tmpBinFile.Close()
	defer os.Remove(tmpBinPath)

	compileArgs = append(compileArgs, "-O", srcPath, "-o", tmpBinPath)
	compileCtx, cancel := context.WithTimeout(bgCtx, macHelperCompileTimeout)
	defer cancel()
	if _, err := process.CombinedOutput(compileCtx, exec.Command(swiftc, compileArgs...), time.Second); err != nil {
		if bgCtx.Err() == nil {
			c.markCompiledRejected(digest)
		}
		return "", err
	}

	outFile, err := os.OpenFile(tmpBinPath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	outInfo, statErr := outFile.Stat()
	if statErr != nil || !outInfo.Mode().IsRegular() {
		_ = outFile.Close()
		return "", errMacQueryHelperUnavailable
	}
	outStat, ok := outInfo.Sys().(*syscall.Stat_t)
	if !ok || outStat.Uid != uint32(os.Getuid()) || outStat.Nlink != 1 {
		_ = outFile.Close()
		return "", errMacQueryHelperUnavailable
	}
	chmodErr := outFile.Chmod(0o700)
	_ = outFile.Close()
	if chmodErr != nil {
		return "", chmodErr
	}
	if !validOwnedExecutableFile(tmpBinPath) {
		return "", errMacQueryHelperUnavailable
	}
	if err := os.Rename(tmpBinPath, binPath); err != nil {
		return "", err
	}

	if entries, readErr := os.ReadDir(cacheDir); readErr == nil {
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, "mac-cg-query-") && name != binName {
				_ = os.Remove(filepath.Join(cacheDir, name))
			}
		}
	}
	return binPath, nil
}

func (c *macCGQueryClient) startOrReuseDetached(bgCtx context.Context) (*macCGQueryProcess, bool, error) {
	c.startMu.Lock()
	defer c.startMu.Unlock()

	c.mu.Lock()
	existing := c.proc
	c.mu.Unlock()
	if existing != nil && !existing.isClosed() {
		return existing, true, nil
	}
	if bgCtx.Err() != nil {
		return nil, false, bgCtx.Err()
	}

	if bundled := strings.TrimSpace(macQueryDiscoverBundledHelper()); bundled != "" {
		if key, ok := bundledCandidateKey(bundled); ok && !c.isBundledRejected(key) {
			caps := c.bundledCapabilities(bundled, key)
			if !caps.queryDaemon {
				c.markBundledRejected(key)
			} else {
				proc, err := startMacCGQueryProcess(bgCtx, bundled, macQueryHelperHandshakeBudget)
				if err == nil {
					proc.bundled = true
					proc.captureFrame = caps.captureFrame
					c.mu.Lock()
					if bgCtx.Err() != nil {
						c.mu.Unlock()
						proc.close()
						<-proc.done
						return nil, false, bgCtx.Err()
					}
					c.proc = proc
					c.mu.Unlock()
					return proc, false, nil
				}
				if bgCtx.Err() != nil {
					return nil, false, bgCtx.Err()
				}
				c.markBundledRejected(key)
			}
		}
	}

	compiled, err := c.ensureCompiledHelper(bgCtx)
	if err != nil {
		return nil, false, err
	}
	if bgCtx.Err() != nil {
		return nil, false, bgCtx.Err()
	}
	proc, err := startMacCGQueryProcess(bgCtx, compiled, macQueryHelperHandshakeBudget)
	if err != nil {
		if bgCtx.Err() == nil {
			c.markCompiledRejected(embeddedQueryBinaryDigest())
			_ = os.Remove(compiled)
		}
		return nil, false, err
	}
	c.mu.Lock()
	if bgCtx.Err() != nil {
		c.mu.Unlock()
		proc.close()
		<-proc.done
		return nil, false, bgCtx.Err()
	}
	c.proc = proc
	c.mu.Unlock()
	return proc, false, nil
}

func (c *macCGQueryClient) ensureProcess(ctx context.Context) (*macCGQueryProcess, bool, error) {
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}

	c.mu.Lock()
	if c.proc != nil && !c.proc.isClosed() {
		proc := c.proc
		c.mu.Unlock()
		return proc, true, nil
	}
	flight := c.flight
	if flight == nil {
		bgCtx := c.backgroundContextLocked()
		flight = &macStartFlight{done: make(chan struct{})}
		c.flight = flight
		go func(f *macStartFlight, detachedCtx context.Context) {
			f.proc, f.reused, f.err = c.startOrReuseDetached(detachedCtx)
			c.mu.Lock()
			if c.flight == f {
				c.flight = nil
			}
			c.mu.Unlock()
			close(f.done)
		}(flight, bgCtx)
	}
	c.mu.Unlock()

	select {
	case <-flight.done:
		return flight.proc, flight.reused, flight.err
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}

func (c *macCGQueryClient) query(ctx context.Context, payload map[string]any) (json.RawMessage, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	for attempt := range 2 {
		proc, reused, err := c.ensureProcess(ctx)
		if err != nil {
			return nil, err
		}
		lookupCtx, cancel := context.WithTimeout(ctx, macQueryHelperLookupTimeout)
		raw, callErr := proc.call(lookupCtx, payload)
		cancel()
		if callErr == nil {
			return raw, nil
		}
		if proc.isClosed() || errors.Is(callErr, errMacQueryHelperClosed) {
			c.evictAndClose(proc)
			if reused && attempt == 0 && ctx.Err() == nil {
				continue
			}
			return nil, callErr
		}
		if ctx.Err() == nil && errors.Is(callErr, context.DeadlineExceeded) {
			// Helper hung past macLookupTimeout while caller context is still live.
			c.evictAndClose(proc)
		}
		return nil, callErr
	}
	return nil, errMacQueryHelperUnavailable
}

func queryMacWindowDisplayInfo(ctx context.Context, pid int, windowID float64) (windowDisplayInfo, bool, error) {
	wid := int64(windowID)
	if wid <= 0 {
		return windowDisplayInfo{}, false, nil
	}
	raw, err := defaultMacCGQueryClient.query(ctx, map[string]any{
		"op":        "window_display_info",
		"pid":       pid,
		"window_id": wid,
	})
	if err != nil {
		return windowDisplayInfo{}, false, err
	}
	var info windowDisplayInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return windowDisplayInfo{}, false, err
	}
	if !info.Found {
		return windowDisplayInfo{}, false, nil
	}
	return info, true, nil
}

func queryMacModalPanels(ctx context.Context, pid int) ([]modalPanel, error) {
	req := map[string]any{
		"op":     "modal_panels",
		"pid":    pid,
		"layers": []int{modalPanelLayer, floatingPanelLayer},
	}
	if macAXFallbackAllowed(ctx, pid) {
		req["allow_ax_fallback"] = true
	}
	raw, err := defaultMacCGQueryClient.query(ctx, req)
	if err != nil {
		return nil, err
	}
	var panels []modalPanel
	if err := json.Unmarshal(raw, &panels); err != nil {
		return nil, err
	}
	return panels, nil
}

func queryMacAllFloatingPanels(ctx context.Context) ([]modalPanel, error) {
	raw, err := defaultMacCGQueryClient.query(ctx, map[string]any{
		"op":    "all_floating_panels",
		"layer": floatingPanelLayer,
	})
	if err != nil {
		return nil, err
	}
	var panels []modalPanel
	if err := json.Unmarshal(raw, &panels); err != nil {
		return nil, err
	}
	return panels, nil
}

func queryMacAppPathByName(ctx context.Context, name string) (string, error) {
	raw, err := defaultMacCGQueryClient.query(ctx, map[string]any{
		"op":   "app_path_by_name",
		"name": name,
	})
	if err != nil {
		return "", err
	}
	var resolved string
	if err := json.Unmarshal(raw, &resolved); err != nil {
		return "", err
	}
	return strings.TrimSpace(resolved), nil
}

func queryMacActivateAppPID(ctx context.Context, pid int) error {
	raw, err := defaultMacCGQueryClient.query(ctx, map[string]any{
		"op":  "activate_pid",
		"pid": pid,
	})
	if err != nil {
		return err
	}
	var status string
	if err := json.Unmarshal(raw, &status); err != nil {
		return err
	}
	return nil
}

func queryMacHelperAXTrusted(ctx context.Context, probePID ...int) (bool, error) {
	req := map[string]any{
		"op": "ax_trusted",
	}
	if len(probePID) > 0 && probePID[0] > 0 {
		req["pid"] = probePID[0]
	}
	raw, err := defaultMacCGQueryClient.query(ctx, req)
	if err != nil {
		return false, err
	}
	var trusted bool
	if err := json.Unmarshal(raw, &trusted); err != nil {
		return false, err
	}
	return trusted, nil
}

func queryMacEnableElectronAX(ctx context.Context, pid int) (bool, error) {
	if pid <= 0 {
		return false, nil
	}
	raw, err := defaultMacCGQueryClient.query(ctx, map[string]any{
		"op":  "enable_electron_ax",
		"pid": pid,
	})
	if err != nil {
		return false, err
	}
	var res struct {
		Applied bool `json:"applied"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return false, err
	}
	return res.Applied, nil
}

// queryOnceNoRetry dispatches a side-effecting helper request at most once and
// wraps pre-dispatch failures with errNotSent so callers can distinguish
// unattempted writes from unknown-outcome writes after dispatch.
func (c *macCGQueryClient) queryOnceNoRetry(ctx context.Context, payload map[string]any) (json.RawMessage, error) {
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%w: %w", errNotSent, ctx.Err())
	}
	proc, _, err := c.ensureProcess(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errNotSent, err)
	}
	lookupCtx, cancel := context.WithTimeout(ctx, macQueryHelperLookupTimeout)
	raw, callErr := proc.call(lookupCtx, payload)
	cancel()
	if callErr == nil {
		return raw, nil
	}
	if proc.isClosed() || errors.Is(callErr, errMacQueryHelperClosed) || (ctx.Err() == nil && errors.Is(callErr, context.DeadlineExceeded)) {
		c.evictAndClose(proc)
	}
	return nil, callErr
}

func queryMacBackgroundAXType(ctx context.Context, pid int, windowID int64, text string, replaceAll bool) (macBackgroundAXTypeResult, error) {
	if pid <= 0 {
		return macBackgroundAXTypeResult{Status: "ineligible", Reason: "invalid_pid"}, nil
	}
	payload := map[string]any{
		"op":          "background_ax_type",
		"pid":         pid,
		"text":        text,
		"replace_all": replaceAll,
	}
	if windowID > 0 {
		payload["window_id"] = windowID
	}
	raw, err := defaultMacCGQueryClient.queryOnceNoRetry(ctx, payload)
	if err != nil {
		return macBackgroundAXTypeResult{}, err
	}
	var res macBackgroundAXTypeResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return macBackgroundAXTypeResult{}, err
	}
	return res, nil
}

func queryMacBackgroundAXPress(ctx context.Context, req macBackgroundAXPressRequest) (macBackgroundAXPressResult, error) {
	if req.PID <= 0 || req.WindowID <= 0 {
		return macBackgroundAXPressResult{Status: "ineligible", Reason: "invalid_target"}, nil
	}
	payload := map[string]any{
		"op":         "background_ax_press",
		"pid":        req.PID,
		"window_id":  req.WindowID,
		"role":       req.Role,
		"identifier": req.Identifier,
		"label":      req.Label,
		"has_point":  req.HasPoint,
		"screen_x":   req.ScreenX,
		"screen_y":   req.ScreenY,
	}
	raw, err := defaultMacCGQueryClient.queryOnceNoRetry(ctx, payload)
	if err != nil {
		return macBackgroundAXPressResult{}, err
	}
	var res macBackgroundAXPressResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return macBackgroundAXPressResult{}, err
	}
	return res, nil
}

func warmupMacCGQueryAsync() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), macHelperCompileTimeout+macQueryHelperHandshakeBudget)
		defer cancel()
		_, _, _ = defaultMacCGQueryClient.ensureProcess(ctx)
	}()
}

func queryMacPasteboardChangeCount(ctx context.Context) (int64, error) {
	raw, err := defaultMacCGQueryClient.query(ctx, map[string]any{
		"op": "pasteboard_change_count",
	})
	if err != nil {
		return 0, err
	}
	var count int64
	if err := json.Unmarshal(raw, &count); err != nil {
		return 0, err
	}
	return count, nil
}

func queryMacPasteboardSaveSet(ctx context.Context, text string) (int64, string, error) {
	raw, err := defaultMacCGQueryClient.queryOnceNoRetry(ctx, map[string]any{
		"op":   "pasteboard_save_set",
		"text": text,
	})
	if err != nil {
		return 0, "", err
	}
	var res struct {
		OK          bool   `json:"ok"`
		ChangeCount int64  `json:"change_count"`
		Archive     string `json:"archive"`
		Error       string `json:"error"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return 0, "", err
	}
	if !res.OK {
		if res.Error != "" {
			return 0, "", errors.New(res.Error)
		}
		return 0, "", errors.New("pasteboard_save_set failed")
	}
	return res.ChangeCount, res.Archive, nil
}

func queryMacPasteboardRestore(ctx context.Context, expectedCount int64, archive string) error {
	_, err := defaultMacCGQueryClient.queryOnceNoRetry(ctx, map[string]any{
		"op":             "pasteboard_restore",
		"expected_count": expectedCount,
		"archive":        archive,
	})
	return err
}

type macWindowInputProbe struct {
	AXTrusted          bool    `json:"ax_trusted"`
	PostEventAccess    bool    `json:"post_event_access"`
	Found              bool    `json:"found"`
	OnScreen           bool    `json:"on_screen"`
	Layer              int     `json:"layer"`
	Alpha              float64 `json:"alpha"`
	X                  float64 `json:"x"`
	Y                  float64 `json:"y"`
	Width              float64 `json:"width"`
	Height             float64 `json:"height"`
	FrontmostPID       int     `json:"frontmost_pid"`
	TopmostLayer0WID   int64   `json:"topmost_layer0_wid"`
	TopmostLayer0PID   int     `json:"topmost_layer0_pid"`
	FrontAllowed       bool    `json:"front_allowed"`
	SystemPromptActive bool    `json:"system_prompt_active"`
	SecureInput        bool    `json:"secure_input"`
	FocusEditable      bool    `json:"focus_editable"`
	FocusID            string  `json:"focus_id"`
	PointOccluded      bool    `json:"point_occluded"`
	PointSystemPrompt  bool    `json:"point_system_prompt"`
}

type macWindowBringToFrontResult struct {
	OK   bool   `json:"ok"`
	Code string `json:"code"`
	macWindowInputProbe
}

type macWindowInjectInputRequest struct {
	PID               int
	WindowID          uint32
	Action            string
	HasExpectedBounds bool
	ExpectedX         float64
	ExpectedY         float64
	ExpectedW         float64
	ExpectedH         float64
	NX                float64
	NY                float64
	ToNX              float64
	ToNY              float64
	Text              string
}

type macWindowInjectInputResult struct {
	OK                 bool   `json:"ok"`
	Code               string `json:"code"`
	FrontAllowed       bool   `json:"front_allowed"`
	SecureInput        bool   `json:"secure_input"`
	SystemPromptActive bool   `json:"system_prompt_active"`
	FocusEditable      bool   `json:"focus_editable"`
	FocusID            string `json:"focus_id"`
}

func queryMacHIDIdleSeconds(ctx context.Context) (float64, error) {
	raw, err := defaultMacCGQueryClient.query(ctx, map[string]any{
		"op": "hid_idle_seconds",
	})
	if err != nil {
		return 0, err
	}
	var secs float64
	if err := json.Unmarshal(raw, &secs); err != nil {
		return 0, err
	}
	return secs, nil
}

func queryMacWindowInputProbe(ctx context.Context, pid int, windowID uint32) (macWindowInputProbe, error) {
	raw, err := defaultMacCGQueryClient.query(ctx, map[string]any{
		"op":        "window_input_probe",
		"pid":       pid,
		"window_id": int64(windowID),
	})
	if err != nil {
		return macWindowInputProbe{}, err
	}
	var probe macWindowInputProbe
	if err := json.Unmarshal(raw, &probe); err != nil {
		return macWindowInputProbe{}, err
	}
	return probe, nil
}

func queryMacWindowBringToFront(ctx context.Context, pid int, windowID uint32) (macWindowBringToFrontResult, error) {
	raw, err := defaultMacCGQueryClient.queryOnceNoRetry(ctx, map[string]any{
		"op":        "window_bring_to_front",
		"pid":       pid,
		"window_id": int64(windowID),
	})
	if err != nil {
		return macWindowBringToFrontResult{}, err
	}
	var res macWindowBringToFrontResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return macWindowBringToFrontResult{}, err
	}
	return res, nil
}

func queryMacWindowInjectInput(ctx context.Context, req macWindowInjectInputRequest) (macWindowInjectInputResult, error) {
	payload := map[string]any{
		"op":                  "window_inject_input",
		"pid":                 req.PID,
		"window_id":           int64(req.WindowID),
		"action":              req.Action,
		"has_expected_bounds": req.HasExpectedBounds,
		"expected_x":          req.ExpectedX,
		"expected_y":          req.ExpectedY,
		"expected_w":          req.ExpectedW,
		"expected_h":          req.ExpectedH,
		"nx":                  req.NX,
		"ny":                  req.NY,
		"to_nx":               req.ToNX,
		"to_ny":               req.ToNY,
		"text":                req.Text,
	}
	raw, err := defaultMacCGQueryClient.queryOnceNoRetry(ctx, payload)
	if err != nil {
		return macWindowInjectInputResult{}, err
	}
	var res macWindowInjectInputResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return macWindowInjectInputResult{}, err
	}
	return res, nil
}
