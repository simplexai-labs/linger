package localtools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	privilegedExecDefaultTimeoutSec = 60
	privilegedExecMinTimeoutSec     = 5
	privilegedExecMaxTimeoutSec     = 300
	privilegedExecMaxArgCount       = 64
	privilegedExecMaxArgBytes       = 2048
	privilegedExecMaxCwdBytes       = 1024
	privilegedExecMaxPasswordBytes  = 4096
	privilegedExecMaxOutputBytes    = 32 * 1024
	privilegedExecMaxPreviewBytes   = 2048
	privilegedExecMaxRequestBytes   = 64 * 1024
)

// privilegedExecRequest is sent by the local TeamHub process over the private
// authenticated daemon bridge. PasswordB64 carries standard base64 encoded
// password bytes so the daemon decodes straight into a mutable []byte slice
// and zeros it without creating immutable Go string copies.
type privilegedExecRequest struct {
	DecisionID         string   `json:"decision_id"`
	ComputerID         string   `json:"computer_id"`
	Argv               []string `json:"argv"`
	Cwd                string   `json:"cwd"`
	CommandDigest      string   `json:"command_digest"`
	RequiresPassword   bool     `json:"requires_password"`
	PasswordB64        []byte   `json:"-"`
	ExecTimeoutSeconds int      `json:"exec_timeout_seconds"`
}

// privilegedExecResponse returns only redacted execution metadata and bounded
// scrubbed output. It never contains passwords.
type privilegedExecResponse struct {
	Outcome       string `json:"outcome"` // succeeded | exec_failed | auth_failed | exec_timeout | unsupported_platform
	ExitCode      int    `json:"exit_code"`
	DurationMS    int64  `json:"duration_ms"`
	Output        string `json:"output,omitempty"`
	OutputPreview string `json:"output_preview,omitempty"`
	ErrorCode     string `json:"error_code,omitempty"`
	ErrorMessage  string `json:"error_message,omitempty"`
}

type canonicalPrivilegedCommand struct {
	ComputerID string   `json:"computer_id"`
	Argv       []string `json:"argv"`
	Cwd        string   `json:"cwd"`
}

// PrivilegedExecCommandDigest computes the canonical lowercase SHA-256 hex
// digest binding (computer_id, argv, cwd) across TeamHub card creation, user
// confirmation, and local-daemon execution.
func PrivilegedExecCommandDigest(computerID string, argv []string, cwd string) string {
	encoded, _ := json.Marshal(canonicalPrivilegedCommand{
		ComputerID: strings.TrimSpace(computerID),
		Argv:       argv,
		Cwd:        cwd,
	})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

var blockedPrivilegedExactBases = map[string]bool{
	"sh":         true,
	"bash":       true,
	"zsh":        true,
	"dash":       true,
	"fish":       true,
	"csh":        true,
	"tcsh":       true,
	"ksh":        true,
	"ash":        true,
	"python":     true,
	"python2":    true,
	"python3":    true,
	"node":       true,
	"nodejs":     true,
	"deno":       true,
	"bun":        true,
	"perl":       true,
	"ruby":       true,
	"php":        true,
	"lua":        true,
	"luajit":     true,
	"pwsh":       true,
	"powershell": true,
	"awk":        true,
	"gawk":       true,
	"nawk":       true,
	"mawk":       true,
	"sudo":       true,
	"su":         true,
	"doas":       true,
	"pkexec":     true,
	"osascript":  true,
	"tccutil":    true,
	"env":        true,
	"xargs":      true,
	"find":       true,
}

var blockedPrivilegedVersionedPrefixes = []string{
	"python2.",
	"python3.",
	"perl5.",
	"ruby2.",
	"ruby3.",
	"php7",
	"php8",
	"lua5.",
}

var blockedLingerSelfPaths = []string{
	"/.linger",
	".linger-canary",
	".simplexai",
	"application support/linger",
	"linger/computer/state",
	"teamhub-commands.json",
}

func isBlockedPrivilegedExecutable(executable string) bool {
	base := strings.ToLower(path.Base(strings.ReplaceAll(strings.TrimSpace(executable), `\`, "/")))
	base = strings.TrimSuffix(base, ".exe")
	if base == "" || base == "." || base == "/" {
		return true
	}
	if blockedPrivilegedExactBases[base] {
		return true
	}
	for _, prefix := range blockedPrivilegedVersionedPrefixes {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	return false
}

func normalizeSlashPath(value string) string {
	return strings.ReplaceAll(strings.TrimSpace(value), `\`, "/")
}

func candidatePathsFromArg(arg, cwd string) []string {
	norm := normalizeSlashPath(arg)
	candidates := []string{norm}
	if _, after, ok := strings.Cut(norm, "="); ok && after != "" {
		candidates = append(candidates, after)
	}
	out := make([]string, 0, len(candidates)*2)
	cleanCwd := path.Clean(normalizeSlashPath(cwd))
	for _, raw := range candidates {
		cleaned := path.Clean(raw)
		out = append(out, raw, cleaned)
		if !strings.HasPrefix(raw, "/") && cleanCwd != "" && cleanCwd != "." {
			out = append(out, path.Clean(path.Join(cleanCwd, raw)))
		}
	}
	return out
}

func matchesBlockedLingerPath(candidate string) bool {
	lower := strings.ToLower(candidate)
	if lower == ".linger" || strings.HasPrefix(lower, ".linger/") {
		return true
	}
	for _, protected := range blockedLingerSelfPaths {
		if strings.Contains(lower, protected) {
			return true
		}
	}
	return false
}

func containsBlockedLingerPath(value, cwd string) bool {
	for _, candidate := range candidatePathsFromArg(value, cwd) {
		if matchesBlockedLingerPath(candidate) {
			return true
		}
	}
	return false
}

func pathMatchesProtectedRoot(candidate, protectedRoot string) bool {
	root := strings.ToLower(path.Clean(normalizeSlashPath(protectedRoot)))
	if root == "" || root == "." || root == "/" {
		return false
	}
	cleanCand := strings.ToLower(path.Clean(normalizeSlashPath(candidate)))
	return cleanCand == root || strings.HasPrefix(cleanCand, root+"/")
}

func validatePrivilegedExecDaemonPaths(argv []string, cwd, stateDir, takeoverPath string) error {
	protectedRoots := make([]string, 0, 2)
	if strings.TrimSpace(stateDir) != "" {
		protectedRoots = append(protectedRoots, stateDir)
	}
	if strings.TrimSpace(takeoverPath) != "" {
		protectedRoots = append(protectedRoots, takeoverPath)
	}
	if len(protectedRoots) == 0 {
		return nil
	}
	checkValue := func(val string) bool {
		for _, candidate := range candidatePathsFromArg(val, cwd) {
			for _, root := range protectedRoots {
				if pathMatchesProtectedRoot(candidate, root) {
					return true
				}
			}
		}
		return false
	}
	if checkValue(cwd) {
		return errors.New("cwd targeting Linger daemon state or socket path is forbidden")
	}
	for _, arg := range argv {
		if checkValue(arg) {
			return errors.New("arguments targeting Linger daemon state or socket path are forbidden")
		}
	}
	return nil
}

// ValidatePrivilegedExecCommand enforces V1 single-command argv[] policy:
// shell:false, non-empty absolute cwd, no NUL bytes, no interpreters or
// escalators, and no arguments targeting Linger's own credential/state paths.
func ValidatePrivilegedExecCommand(argv []string, cwd string) error {
	if len(argv) == 0 || len(argv) > privilegedExecMaxArgCount {
		return errors.New("argv must contain 1 to 64 arguments")
	}
	if cwd == "" || len(cwd) > privilegedExecMaxCwdBytes || strings.ContainsAny(cwd, "\x00\r\n") || !filepath.IsAbs(cwd) {
		return errors.New("cwd must be an absolute path without NUL or newline characters")
	}
	if containsBlockedLingerPath(cwd, cwd) {
		return errors.New("cwd targeting Linger internal state or credentials is forbidden")
	}
	if strings.ContainsAny(argv[0], " \t\r\n\x00") || strings.TrimSpace(argv[0]) == "" {
		return errors.New("executable must be a single non-empty token")
	}
	if isBlockedPrivilegedExecutable(argv[0]) {
		return errors.New("executable is blocked by V1 single-command privileged execution policy")
	}
	for _, arg := range argv {
		if arg == "" || len(arg) > privilegedExecMaxArgBytes || strings.ContainsRune(arg, 0) {
			return errors.New("each argument must be non-empty, <= 2048 bytes, and contain no NUL bytes")
		}
		if containsBlockedLingerPath(arg, cwd) {
			return errors.New("arguments targeting Linger internal state or credentials are forbidden")
		}
	}
	return nil
}

// decodePrivilegedExecRequest parses the JSON request while extracting
// password_b64 directly into a mutable []byte without allocating a Go string
// for the plaintext secret.
func decodePrivilegedExecRequest(raw []byte) (privilegedExecRequest, error) {
	var envelope struct {
		DecisionID         string          `json:"decision_id"`
		ComputerID         string          `json:"computer_id"`
		Argv               []string        `json:"argv"`
		Cwd                string          `json:"cwd"`
		CommandDigest      string          `json:"command_digest"`
		RequiresPassword   bool            `json:"requires_password"`
		PasswordB64        json.RawMessage `json:"password_b64"`
		ExecTimeoutSeconds int             `json:"exec_timeout_seconds"`
	}
	defer func() {
		clear(envelope.PasswordB64)
		runtime.KeepAlive(envelope.PasswordB64)
	}()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&envelope); err != nil {
		return privilegedExecRequest{}, err
	}
	req := privilegedExecRequest{
		DecisionID:         strings.TrimSpace(envelope.DecisionID),
		ComputerID:         strings.TrimSpace(envelope.ComputerID),
		Argv:               envelope.Argv,
		Cwd:                envelope.Cwd,
		CommandDigest:      strings.TrimSpace(envelope.CommandDigest),
		RequiresPassword:   envelope.RequiresPassword,
		ExecTimeoutSeconds: envelope.ExecTimeoutSeconds,
	}
	if len(envelope.PasswordB64) > 0 && !bytes.Equal(bytes.TrimSpace(envelope.PasswordB64), []byte("null")) {
		trimmed := bytes.TrimSpace(envelope.PasswordB64)
		if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
			return privilegedExecRequest{}, errors.New("password_b64 must be a JSON string")
		}
		encoded := trimmed[1 : len(trimmed)-1]
		dst := make([]byte, base64.StdEncoding.DecodedLen(len(encoded)))
		n, err := base64.StdEncoding.Decode(dst, encoded)
		if err != nil {
			clear(dst)
			return privilegedExecRequest{}, errors.New("invalid password_b64 encoding")
		}
		req.PasswordB64 = dst[:n]
	}
	return req, nil
}

func validatePrivilegedPasswordBytes(password []byte) error {
	if len(password) == 0 || len(password) > privilegedExecMaxPasswordBytes {
		return errors.New("password length out of range")
	}
	if bytes.IndexByte(password, 0) >= 0 || bytes.IndexByte(password, '\n') >= 0 || bytes.IndexByte(password, '\r') >= 0 {
		return errors.New("password must not contain NUL or newline characters")
	}
	if len(bytes.TrimSpace(password)) == 0 {
		return errors.New("password must not be whitespace-only")
	}
	return nil
}

func (b *takeoverBridge) targetComputerID() string {
	if b == nil {
		return ""
	}
	if b.privilegedExecComputerID != "" {
		return strings.TrimSpace(b.privilegedExecComputerID)
	}
	if b.manager != nil {
		return strings.TrimSpace(b.manager.options.ComputerID)
	}
	return ""
}

func (b *takeoverBridge) servePrivilegedExec(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, privilegedExecMaxRequestBytes))
	defer func() {
		clear(rawBody)
		runtime.KeepAlive(rawBody)
	}()
	if err != nil {
		writeTakeoverBridgeResponse(w, http.StatusBadRequest, &takeoverBridgeErr{
			Code:    "INVALID_REQUEST",
			Message: "Privileged execution request is invalid",
		})
		return
	}
	req, err := decodePrivilegedExecRequest(rawBody)
	defer func() {
		clear(req.PasswordB64)
		runtime.KeepAlive(req.PasswordB64)
	}()
	if err != nil {
		writeTakeoverBridgeResponse(w, http.StatusBadRequest, &takeoverBridgeErr{
			Code:    "INVALID_REQUEST",
			Message: "Privileged execution payload is malformed",
		})
		return
	}
	if req.ComputerID == "" {
		writeTakeoverBridgeResponse(w, http.StatusBadRequest, &takeoverBridgeErr{
			Code:    "INVALID_REQUEST",
			Message: "Target computer_id is required",
		})
		return
	}
	expectedComputerID := b.targetComputerID()
	if expectedComputerID == "" ||
		subtle.ConstantTimeCompare([]byte(req.ComputerID), []byte(expectedComputerID)) != 1 {
		writeTakeoverBridgeResponse(w, http.StatusConflict, &takeoverBridgeErr{
			Code:    "COMPUTER_MISMATCH",
			Message: "Target computer_id does not match this local daemon",
		})
		return
	}
	if err := ValidatePrivilegedExecCommand(req.Argv, req.Cwd); err != nil {
		writeTakeoverBridgeResponse(w, http.StatusBadRequest, &takeoverBridgeErr{
			Code:    "INVALID_COMMAND",
			Message: err.Error(),
		})
		return
	}
	var stateDir, takeoverPath string
	if b != nil && b.manager != nil {
		stateDir = b.manager.options.StateDirectory
		takeoverPath = b.manager.options.TakeoverPath
	}
	if err := validatePrivilegedExecDaemonPaths(req.Argv, req.Cwd, stateDir, takeoverPath); err != nil {
		writeTakeoverBridgeResponse(w, http.StatusBadRequest, &takeoverBridgeErr{
			Code:    "INVALID_COMMAND",
			Message: err.Error(),
		})
		return
	}
	expectedDigest := PrivilegedExecCommandDigest(req.ComputerID, req.Argv, req.Cwd)
	if len(req.CommandDigest) != 64 || subtle.ConstantTimeCompare([]byte(req.CommandDigest), []byte(expectedDigest)) != 1 {
		writeTakeoverBridgeResponse(w, http.StatusConflict, &takeoverBridgeErr{
			Code:    "COMMAND_DIGEST_MISMATCH",
			Message: "Command digest does not match frozen computer_id, argv, and cwd",
		})
		return
	}
	if req.RequiresPassword {
		if err := validatePrivilegedPasswordBytes(req.PasswordB64); err != nil {
			writeTakeoverBridgeResponse(w, http.StatusBadRequest, &takeoverBridgeErr{
				Code:    "INVALID_REQUEST",
				Message: "Administrator password is invalid",
			})
			return
		}
	}
	timeoutSec := req.ExecTimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = privilegedExecDefaultTimeoutSec
	}
	if timeoutSec < privilegedExecMinTimeoutSec {
		timeoutSec = privilegedExecMinTimeoutSec
	}
	if timeoutSec > privilegedExecMaxTimeoutSec {
		timeoutSec = privilegedExecMaxTimeoutSec
	}
	timeout := time.Duration(timeoutSec) * time.Second
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(timeout + 15*time.Second))

	execCtx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	res := b.runPrivilegedExec(execCtx, req.Argv, req.Cwd, req.RequiresPassword, req.PasswordB64)
	writeTakeoverBridgeResponse(w, http.StatusOK, res)
}

var redactedBytes = []byte("[REDACTED]")

// byteSecretScrubber is a streaming, chunk-boundary-safe redactor operating on
// mutable []byte buffers so sensitive needles can be zeroed after execution.
type byteSecretScrubber struct {
	needles      [][]byte
	maxNeedleLen int
	pending      []byte
}

func newByteSecretScrubber(secret []byte) *byteSecretScrubber {
	if len(secret) == 0 {
		return &byteSecretScrubber{}
	}
	var needles [][]byte
	addUnique := func(candidate []byte, minLen int) {
		if len(candidate) < minLen {
			return
		}
		for _, existing := range needles {
			if bytes.Equal(existing, candidate) {
				return
			}
		}
		cp := make([]byte, len(candidate))
		copy(cp, candidate)
		needles = append(needles, cp)
	}
	addUnique(secret, 3)
	trimmed := bytes.TrimSpace(secret)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, secret) {
		addUnique(trimmed, 3)
	}
	bases := [][]byte{secret}
	if len(trimmed) > 0 && !bytes.Equal(trimmed, secret) {
		bases = append(bases, trimmed)
	}
	for _, base := range bases {
		if len(base) < 4 {
			continue
		}
		b64 := make([]byte, base64.StdEncoding.EncodedLen(len(base)))
		base64.StdEncoding.Encode(b64, base)
		addUnique(b64, 4)
		clear(b64)

		b64url := make([]byte, base64.RawURLEncoding.EncodedLen(len(base)))
		base64.RawURLEncoding.Encode(b64url, base)
		addUnique(b64url, 4)
		clear(b64url)

		urlEscaped := urlEscapeBytes(base)
		addUnique(urlEscaped, 4)
		clear(urlEscaped)
	}
	sort.Slice(needles, func(i, j int) bool {
		return len(needles[i]) > len(needles[j])
	})
	maxLen := 0
	for _, n := range needles {
		if len(n) > maxLen {
			maxLen = len(n)
		}
	}
	return &byteSecretScrubber{needles: needles, maxNeedleLen: maxLen}
}

// urlEscapeBytes computes RFC 3986 percent-encoding equivalent to
// encodeURIComponent purely on []byte without allocating an immutable string.
func urlEscapeBytes(src []byte) []byte {
	const hexDigits = "0123456789ABCDEF"
	out := make([]byte, 0, len(src)*3)
	for _, b := range src {
		if (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') ||
			b == '-' || b == '_' || b == '.' || b == '~' || b == '!' || b == '\'' || b == '(' || b == ')' || b == '*' {
			out = append(out, b)
		} else {
			out = append(out, '%', hexDigits[b>>4], hexDigits[b&0x0f])
		}
	}
	return out
}

func (s *byteSecretScrubber) Zero() {
	if s == nil {
		return
	}
	for _, n := range s.needles {
		clear(n)
	}
	s.needles = nil
	clear(s.pending)
	s.pending = nil
	runtime.KeepAlive(s)
}

func (s *byteSecretScrubber) WriteChunk(chunk []byte) []byte {
	if len(chunk) == 0 {
		return nil
	}
	if s == nil || s.maxNeedleLen == 0 {
		out := make([]byte, len(chunk))
		copy(out, chunk)
		return out
	}
	combined := make([]byte, len(s.pending)+len(chunk))
	copy(combined, s.pending)
	copy(combined[len(s.pending):], chunk)
	clear(s.pending)
	out, tail := s.replaceAll(combined, false)
	s.pending = tail
	clear(combined)
	return out
}

func (s *byteSecretScrubber) Flush() []byte {
	if s == nil || len(s.pending) == 0 {
		return nil
	}
	rem := s.pending
	s.pending = nil
	defer clear(rem)
	if s.maxNeedleLen == 0 {
		out := make([]byte, len(rem))
		copy(out, rem)
		return out
	}
	out, _ := s.replaceAll(rem, true)
	return out
}

func (s *byteSecretScrubber) replaceAll(text []byte, isFinal bool) ([]byte, []byte) {
	var out []byte
	cursor := 0
	for cursor < len(text) {
		bestIndex := -1
		bestLen := 0
		for _, needle := range s.needles {
			idx := bytes.Index(text[cursor:], needle)
			if idx < 0 {
				continue
			}
			absIdx := cursor + idx
			if bestIndex == -1 || absIdx < bestIndex || (absIdx == bestIndex && len(needle) > bestLen) {
				bestIndex = absIdx
				bestLen = len(needle)
			}
		}
		if bestIndex == -1 {
			break
		}
		if !isFinal && bestIndex+s.maxNeedleLen > len(text) {
			safeEnd := bestIndex
			if candidate := len(text) - (s.maxNeedleLen - 1); candidate > cursor && candidate < safeEnd {
				safeEnd = candidate
			}
			out = append(out, text[cursor:safeEnd]...)
			tail := make([]byte, len(text)-safeEnd)
			copy(tail, text[safeEnd:])
			return out, tail
		}
		out = append(out, text[cursor:bestIndex]...)
		out = append(out, redactedBytes...)
		cursor = bestIndex + bestLen
	}
	rest := text[cursor:]
	if isFinal || s.maxNeedleLen <= 1 {
		out = append(out, rest...)
		return out, nil
	}
	keep := min(len(rest), s.maxNeedleLen-1)
	out = append(out, rest[:len(rest)-keep]...)
	tail := make([]byte, keep)
	copy(tail, rest[len(rest)-keep:])
	return out, tail
}

type boundedScrubbedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newBoundedScrubbedBuffer(limit int) *boundedScrubbedBuffer {
	return &boundedScrubbedBuffer{limit: limit}
}

func (b *boundedScrubbedBuffer) Append(p []byte) {
	if len(p) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return
	}
	if len(p) > rem {
		b.buf.Write(p[:rem])
		b.truncated = true
		return
	}
	b.buf.Write(p)
}

func (b *boundedScrubbedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	raw := b.buf.Bytes()
	// When truncated at the byte limit, trim at most 3 trailing incomplete UTF-8
	// continuation bytes in O(1) without dropping valid text after earlier raw bytes.
	if b.truncated {
		for trimmed := 0; trimmed < 3 && len(raw) > 0; trimmed++ {
			r, size := utf8.DecodeLastRune(raw)
			if r != utf8.RuneError || size != 1 {
				break
			}
			raw = raw[:len(raw)-1]
		}
	}
	out := string(raw)
	if b.truncated {
		out += "\n...[output truncated]"
	}
	return out
}
