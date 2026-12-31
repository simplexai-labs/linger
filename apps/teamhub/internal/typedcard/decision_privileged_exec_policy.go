package typedcard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
)

const (
	// PrivilegedExecDefaultTTL is the default lifetime for a privileged_exec
	// authorization card before automatic destruction.
	PrivilegedExecDefaultTTL = 180 * time.Second
	// PrivilegedExecMinTTL is the shortest accepted lifetime for a
	// privileged_exec card.
	PrivilegedExecMinTTL = 60 * time.Second
	// PrivilegedExecMaxTTL is the longest accepted lifetime for a
	// privileged_exec card.
	PrivilegedExecMaxTTL = 300 * time.Second
	// PrivilegedExecDefaultTimeoutSec bounds how long the local computer daemon
	// lets an approved privileged command run when the caller omits a timeout.
	PrivilegedExecDefaultTimeoutSec = 60
	// PrivilegedExecMinTimeoutSec is the minimum command execution timeout.
	PrivilegedExecMinTimeoutSec = 5
	// PrivilegedExecMaxTimeoutSec is the maximum command execution timeout.
	PrivilegedExecMaxTimeoutSec = 300
	// PrivilegedExecOrphanGrace is added to exec_timeout_seconds when scheduling
	// crash recovery for an executing privileged_exec card.
	PrivilegedExecOrphanGrace = 30 * time.Second
	// PrivilegedExecMaxAttempts is the fixed per-card retry cap on incorrect OS
	// administrator passwords before locking the card into terminal failed.
	PrivilegedExecMaxAttempts = 3
	// PrivilegedExecMaxArgCount bounds argv length for V1 single-command policy.
	PrivilegedExecMaxArgCount = 64
	// PrivilegedExecMaxArgBytes bounds each argv element byte length.
	PrivilegedExecMaxArgBytes = 2048
	// PrivilegedExecMaxCwdBytes bounds working directory byte length.
	PrivilegedExecMaxCwdBytes = 1024
	// PrivilegedExecMaxCommandDisplayBytes matches the OpenAPI command_display maxLength.
	PrivilegedExecMaxCommandDisplayBytes = 4096
	// PrivilegedExecMaxOutputPreviewBytes bounds redacted output preview stored on the card.
	PrivilegedExecMaxOutputPreviewBytes = 2048
	// PrivilegedExecMaxNoticeOutputBytes bounds redacted output relayed to the requesting Agent.
	PrivilegedExecMaxNoticeOutputBytes = 16 * 1024

	// OutcomeCodePrivilegedSucceeded marks a privileged_exec card whose bound
	// command exited with status 0.
	OutcomeCodePrivilegedSucceeded = "succeeded"
	// OutcomeCodePrivilegedExecFailed marks a privileged_exec card whose bound
	// command exited with a non-zero status.
	OutcomeCodePrivilegedExecFailed = "exec_failed"
	// OutcomeCodePrivilegedAuthFailedLimit marks a privileged_exec card locked
	// after exhausting its wrong-password retry limit.
	OutcomeCodePrivilegedAuthFailedLimit = "auth_failed_limit"
	// OutcomeCodePrivilegedExecTimeout marks a privileged_exec card terminated
	// because execution exceeded exec_timeout_seconds.
	OutcomeCodePrivilegedExecTimeout = "exec_timeout"
	// OutcomeCodePrivilegedExecUnknown marks a privileged_exec card whose
	// outcome could not be confirmed after dispatch (post-write bridge failure
	// or server crash before settlement).
	OutcomeCodePrivilegedExecUnknown = "exec_unknown"
)

var (
	// ErrPrivilegedDigestMismatch is returned when a caller's confirm_digest
	// does not match the card's frozen (computer_id, argv, cwd) SHA-256 digest.
	ErrPrivilegedDigestMismatch = errors.New("privileged execution command digest mismatch")
	// ErrPrivilegedExpired is returned when a privileged_exec card has expired
	// before authorization is submitted.
	ErrPrivilegedExpired = errors.New("privileged execution decision card has expired")
)

// PrivilegedExecDecision asks the placed Computer's owner to confirm (and
// optionally supply their OS administrator password for) one frozen,
// single-command execution on that Computer. Passwords are never persisted.
type PrivilegedExecDecision struct {
	Title              string
	Purpose            string
	Argv               []string
	Cwd                string
	ComputerID         string
	HostName           string
	Platform           string
	RequiresPassword   bool
	TTL                time.Duration
	ExecTimeoutSeconds int
}

// PrivilegedExecResultSummary holds bounded, password-redacted execution
// metadata projected onto a settled privileged_exec card.
type PrivilegedExecResultSummary struct {
	ExitCode      *int   `json:"exit_code,omitempty"`
	DurationMS    *int64 `json:"duration_ms,omitempty"`
	OutputPreview string `json:"output_preview,omitempty"`
}

type privilegedExecView struct {
	Title              string                       `json:"title"`
	Purpose            string                       `json:"purpose"`
	CommandDisplay     string                       `json:"command_display"`
	Argv               []string                     `json:"argv"`
	Cwd                string                       `json:"cwd"`
	ComputerID         string                       `json:"computer_id"`
	HostName           string                       `json:"host_name"`
	Platform           string                       `json:"platform"`
	CommandDigest      string                       `json:"command_digest"`
	RiskLevel          string                       `json:"risk_level"`
	RequiresPassword   bool                         `json:"requires_password"`
	ExpiresAt          *time.Time                   `json:"expires_at,omitempty"`
	MaxAttempts        int                          `json:"max_attempts"`
	AttemptsUsed       int                          `json:"attempts_used"`
	ExecTimeoutSeconds int                          `json:"exec_timeout_seconds"`
	Result             *PrivilegedExecResultSummary `json:"result,omitempty"`
}

type privilegedExecResultData struct {
	ExitCode   *int   `json:"exit_code,omitempty"`
	DurationMS *int64 `json:"duration_ms,omitempty"`
	Output     string `json:"output,omitempty"`
}

// PrivilegedExecClaim represents a privileged_exec card that has atomically
// transitioned from pending to executing and is ready to dispatch over the
// local computer daemon bridge.
type PrivilegedExecClaim struct {
	DecisionID         string
	TenantID           string
	RoomID             string
	MessageID          string
	CallerActorID      string
	DeciderActorID     string
	RequestedByActorID string
	AlterEgoTaskID     string
	ComputerID         string
	Argv               []string
	Cwd                string
	CommandDigest      string
	RequiresPassword   bool
	ExecTimeoutSeconds int
	MaxAttempts        int
	AttemptsUsed       int
	ExecutingVersion   int64
}

// PrivilegedExecExecutionOutcome carries the redacted execution outcome back
// from the local computer daemon to settle or roll back the executing card.
type PrivilegedExecExecutionOutcome struct {
	// Kind is one of: "succeeded", "exec_failed", "exec_timeout",
	// "exec_unknown", "auth_failed", or "daemon_unavailable".
	Kind          string
	ExitCode      int
	DurationMS    int64
	Output        string
	OutputPreview string
	ErrorMessage  string
}

// PrivilegedExecFinishResult reports the authoritative card state after
// FinishPrivilegedExecExecution commits.
type PrivilegedExecFinishResult struct {
	Status            int
	Body              []byte
	RolledBack        bool
	ExpiredDuringExec bool
	AuthFailed        bool
	AuthLimitReached  bool
	AttemptsUsed      int
	AttemptsRemaining int
	MaxAttempts       int
	Version           int64
}

type canonicalPrivilegedCommand struct {
	ComputerID string   `json:"computer_id"`
	Argv       []string `json:"argv"`
	Cwd        string   `json:"cwd"`
}

// PrivilegedExecCommandDigest computes the canonical lowercase 64-char SHA-256
// hex digest binding (computer_id, argv, cwd) across TeamHub card creation,
// user confirmation, and local-daemon execution.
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

var blockedPrivilegedLingerPaths = []string{
	"/.linger",
	".linger-canary",
	".simplexai",
	"application support/linger",
	"linger/computer/state",
	"teamhub-commands.json",
}

var highRiskPrivilegedExactBases = map[string]bool{
	"rm":           true,
	"dd":           true,
	"mkfs":         true,
	"fdisk":        true,
	"diskutil":     true,
	"launchctl":    true,
	"systemctl":    true,
	"installer":    true,
	"chmod":        true,
	"chown":        true,
	"chgrp":        true,
	"networksetup": true,
	"pfctl":        true,
	"iptables":     true,
	"ufw":          true,
	"firewall-cmd": true,
	"sysctl":       true,
	"mount":        true,
	"umount":       true,
	"kill":         true,
	"killall":      true,
	"pkill":        true,
	"reboot":       true,
	"shutdown":     true,
	"halt":         true,
	"passwd":       true,
	"dscl":         true,
	"useradd":      true,
	"userdel":      true,
	"usermod":      true,
	"visudo":       true,
	"defaults":     true,
	"scutil":       true,
	"spctl":        true,
	"csrutil":      true,
}

func privilegedExecutableBase(executable string) string {
	base := strings.ToLower(path.Base(strings.ReplaceAll(strings.TrimSpace(executable), `\`, "/")))
	return strings.TrimSuffix(base, ".exe")
}

func isBlockedPrivilegedExecutable(executable string) bool {
	base := privilegedExecutableBase(executable)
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

func normalizePrivilegedSlashPath(value string) string {
	return strings.ReplaceAll(strings.TrimSpace(value), `\`, "/")
}

func candidatePrivilegedPathsFromArg(arg, cwd string) []string {
	norm := normalizePrivilegedSlashPath(arg)
	candidates := []string{norm}
	if _, after, ok := strings.Cut(norm, "="); ok && after != "" {
		candidates = append(candidates, after)
	}
	out := make([]string, 0, len(candidates)*3)
	cleanCwd := path.Clean(normalizePrivilegedSlashPath(cwd))
	for _, raw := range candidates {
		cleaned := path.Clean(raw)
		out = append(out, raw, cleaned)
		if !strings.HasPrefix(raw, "/") && cleanCwd != "" && cleanCwd != "." {
			out = append(out, path.Clean(path.Join(cleanCwd, raw)))
		}
	}
	return out
}

func matchesBlockedLingerSelfPath(candidate string) bool {
	lower := strings.ToLower(candidate)
	if lower == ".linger" || strings.HasPrefix(lower, ".linger/") {
		return true
	}
	for _, protected := range blockedPrivilegedLingerPaths {
		if strings.Contains(lower, protected) {
			return true
		}
	}
	return false
}

func containsBlockedLingerSelfPath(value, cwd string) bool {
	for _, candidate := range candidatePrivilegedPathsFromArg(value, cwd) {
		if matchesBlockedLingerSelfPath(candidate) {
			return true
		}
	}
	return false
}

// ValidatePrivilegedExecCommand enforces the V1 single-command argv[] policy:
// non-empty argv (1..64), absolute POSIX cwd, no NUL bytes, no interpreters or
// escalators, and no paths targeting Linger's own credential or state files.
func ValidatePrivilegedExecCommand(argv []string, cwd string) error {
	if len(argv) == 0 || len(argv) > PrivilegedExecMaxArgCount {
		return ErrInvalid
	}
	if cwd == "" || len(cwd) > PrivilegedExecMaxCwdBytes || !strings.HasPrefix(cwd, "/") || strings.ContainsAny(cwd, "\x00\r\n") {
		return ErrInvalid
	}
	if containsBlockedLingerSelfPath(cwd, cwd) {
		return ErrInvalid
	}
	if strings.TrimSpace(argv[0]) == "" || strings.ContainsAny(argv[0], " \t\r\n\x00") {
		return ErrInvalid
	}
	if isBlockedPrivilegedExecutable(argv[0]) {
		return ErrInvalid
	}
	for _, arg := range argv {
		if arg == "" || len(arg) > PrivilegedExecMaxArgBytes || strings.ContainsRune(arg, 0) {
			return ErrInvalid
		}
		if containsBlockedLingerSelfPath(arg, cwd) {
			return ErrInvalid
		}
	}
	return nil
}

// FormatPrivilegedCommandDisplay renders the canonical human-auditable command
// line from argv[] using unambiguous POSIX single-quoting when needed.
func FormatPrivilegedCommandDisplay(argv []string, requiresPassword bool) string {
	parts := make([]string, 0, len(argv)+1)
	if requiresPassword {
		parts = append(parts, "sudo")
	}
	for _, arg := range argv {
		parts = append(parts, shellQuoteArg(arg))
	}
	return strings.Join(parts, " ")
}

func shellQuoteArg(arg string) string {
	if arg == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(arg); i++ {
		c := arg[i]
		isSafe := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == '/' || c == ':' || c == '@' || c == '%' || c == '+' || c == '=' || c == ',' || c == '-'
		if !isSafe {
			safe = false
			break
		}
	}
	if safe {
		return arg
	}
	return "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
}

// ClassifyPrivilegedRiskLevel classifies a validated privileged command as
// "high" or "medium" based on destructive/system-level commands or target paths.
func ClassifyPrivilegedRiskLevel(argv []string, cwd string) string {
	if len(argv) == 0 {
		return "high"
	}
	base := privilegedExecutableBase(argv[0])
	if highRiskPrivilegedExactBases[base] || strings.HasPrefix(base, "mkfs.") {
		return "high"
	}
	systemPrefixes := []string{"/etc/", "/system/", "/library/", "/usr/", "/boot/", "/dev/"}
	checkPath := func(value string) bool {
		lower := strings.ToLower(strings.TrimSpace(value))
		for _, prefix := range systemPrefixes {
			if strings.HasPrefix(lower, prefix) || lower == strings.TrimSuffix(prefix, "/") {
				return true
			}
		}
		return false
	}
	if checkPath(cwd) {
		return "high"
	}
	for _, arg := range argv[1:] {
		if checkPath(arg) {
			return "high"
		}
	}
	return "medium"
}

func (command PrivilegedExecDecision) draft() (decisionDraft, error) {
	title := strings.TrimSpace(command.Title)
	purpose := strings.TrimSpace(command.Purpose)
	computerID := strings.TrimSpace(command.ComputerID)
	hostName := strings.TrimSpace(command.HostName)
	platform := strings.TrimSpace(command.Platform)
	if title == "" || utf8.RuneCountInString(title) > 120 || strings.ContainsAny(title, "\r\n") ||
		purpose == "" || utf8.RuneCountInString(purpose) > 1000 ||
		computerID == "" || len(computerID) > 64 || strings.ContainsAny(computerID, "\r\n\x00") ||
		hostName == "" || utf8.RuneCountInString(hostName) > 120 || strings.ContainsAny(hostName, "\r\n") ||
		(platform != "darwin" && platform != "linux") {
		return decisionDraft{}, ErrInvalid
	}
	if err := ValidatePrivilegedExecCommand(command.Argv, command.Cwd); err != nil {
		return decisionDraft{}, err
	}
	ttl := command.TTL
	if ttl == 0 {
		ttl = PrivilegedExecDefaultTTL
	}
	if ttl < PrivilegedExecMinTTL || ttl > PrivilegedExecMaxTTL {
		return decisionDraft{}, ErrInvalid
	}
	timeoutSec := command.ExecTimeoutSeconds
	if timeoutSec == 0 {
		timeoutSec = PrivilegedExecDefaultTimeoutSec
	}
	if timeoutSec < PrivilegedExecMinTimeoutSec || timeoutSec > PrivilegedExecMaxTimeoutSec {
		return decisionDraft{}, ErrInvalid
	}
	argvCopy := make([]string, len(command.Argv))
	copy(argvCopy, command.Argv)
	commandDisplay := FormatPrivilegedCommandDisplay(argvCopy, command.RequiresPassword)
	if len(commandDisplay) == 0 || len(commandDisplay) > PrivilegedExecMaxCommandDisplayBytes {
		return decisionDraft{}, ErrInvalid
	}
	digest := PrivilegedExecCommandDigest(computerID, argvCopy, command.Cwd)
	riskLevel := ClassifyPrivilegedRiskLevel(argvCopy, command.Cwd)
	approxExpiresAt := time.Now().UTC().Add(ttl)

	view := privilegedExecView{
		Title:              title,
		Purpose:            purpose,
		CommandDisplay:     commandDisplay,
		Argv:               argvCopy,
		Cwd:                command.Cwd,
		ComputerID:         computerID,
		HostName:           hostName,
		Platform:           platform,
		CommandDigest:      digest,
		RiskLevel:          riskLevel,
		RequiresPassword:   command.RequiresPassword,
		ExpiresAt:          &approxExpiresAt,
		MaxAttempts:        PrivilegedExecMaxAttempts,
		AttemptsUsed:       0,
		ExecTimeoutSeconds: timeoutSec,
	}
	return decisionDraft{
		kind:     DecisionKindPrivilegedExec,
		text:     title,
		request:  struct{}{},
		view:     view,
		lifetime: ttl,
	}, nil
}

func privilegedExecCardView(view privilegedExecView, expiresAt pgtype.Timestamptz) (json.RawMessage, error) {
	if expiresAt.Valid {
		t := expiresAt.Time.UTC()
		view.ExpiresAt = &t
	}
	if view.MaxAttempts <= 0 {
		view.MaxAttempts = PrivilegedExecMaxAttempts
	}
	return json.Marshal(view)
}

func privilegedExecNoticeText(
	decisionID string,
	view privilegedExecView,
	status string,
	answer decisionAnswer,
	result decisionStoredResult,
	alterEgo bool,
) (string, error) {
	who, prefix := "The user", "Human interaction "+decisionID+" resolved: "
	if alterEgo {
		who, prefix = "The Sponsor", ""
	}
	var data privilegedExecResultData
	if len(result.Data) > 0 {
		_ = json.Unmarshal(result.Data, &data)
	}
	switch status {
	case "succeeded":
		exitCode := 0
		if data.ExitCode != nil {
			exitCode = *data.ExitCode
		}
		durationMS := int64(0)
		if data.DurationMS != nil {
			durationMS = *data.DurationMS
		}
		outputBlock := "(no output)"
		if strings.TrimSpace(data.Output) != "" {
			outputBlock = data.Output
		}
		return fmt.Sprintf(
			"%s%s authorized and executed %q on %s (exit_code=%d, duration_ms=%d).\nCommand: %s\nOutput:\n%s",
			prefix, who, view.Title, view.HostName, exitCode, durationMS, view.CommandDisplay, outputBlock,
		), nil
	case "failed":
		if result.OutcomeCode == OutcomeCodePrivilegedAuthFailedLimit {
			return fmt.Sprintf(
				"%sPrivileged execution request %q was locked after %d failed administrator password attempts. Ask %s before requesting again; never ask for the password in plain chat.",
				prefix, view.Title, view.MaxAttempts, strings.ToLower(who),
			), nil
		}
		exitCode := 1
		if data.ExitCode != nil {
			exitCode = *data.ExitCode
		}
		durationMS := int64(0)
		if data.DurationMS != nil {
			durationMS = *data.DurationMS
		}
		outputBlock := "(no output)"
		if strings.TrimSpace(data.Output) != "" {
			outputBlock = data.Output
		}
		return fmt.Sprintf(
			"%s%s authorized %q on %s, but the command exited with code %d (duration_ms=%d).\nCommand: %s\nOutput:\n%s",
			prefix, who, view.Title, view.HostName, exitCode, durationMS, view.CommandDisplay, outputBlock,
		), nil
	case "unknown":
		return fmt.Sprintf(
			"%s%s authorized %q on %s, but execution settlement was interrupted and the outcome is unknown. Verify the system state on %s before deciding whether to retry.\nCommand: %s",
			prefix, who, view.Title, view.HostName, view.HostName, view.CommandDisplay,
		), nil
	case "denied":
		return prefix + deniedNotice(fmt.Sprintf("%s declined the privileged execution request %q.", who, view.Title), answer.Comment), nil
	default:
		if result.OutcomeCode == OutcomeCodePrivilegedExecTimeout {
			outputBlock := "(no output)"
			if strings.TrimSpace(data.Output) != "" {
				outputBlock = data.Output
			}
			return fmt.Sprintf(
				"%s%s authorized %q on %s, but execution timed out after %ds and was terminated.\nCommand: %s\nOutput:\n%s",
				prefix, who, view.Title, view.HostName, view.ExecTimeoutSeconds, view.CommandDisplay, outputBlock,
			), nil
		}
		return fmt.Sprintf(
			"%sThe privileged execution request %q expired before authorization. Do not ask for the administrator password in plain chat.",
			prefix, view.Title,
		), nil
	}
}

func truncateUTF8BytesString(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	if maxBytes <= 0 {
		return ""
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut]
}
