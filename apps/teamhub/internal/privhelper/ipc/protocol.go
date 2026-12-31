// Package ipc defines the local control and opaque binary tunnel IPC boundary
// between TeamHub and the optional root/SYSTEM privileged remote helper.
//
// TeamHub uses this package solely for non-privileged status queries, instant
// privilege-reduction actions (pause, phone revocation, emergency session kill),
// read-only audit retrieval, and opaque byte relay of nested Noise_IK tunnels.
// Adding an authorized phone is intentionally excluded from IPC and requires an
// elevated OS administrator ceremony writing directly to the root/SYSTEM store.
package ipc

import (
	"errors"
	"runtime"
	"time"
)

const (
	// DefaultMacOSSocketPath is the root-owned Unix domain socket exposed by the macOS LaunchDaemon.
	DefaultMacOSSocketPath = "/var/run/linger-helper/helper.sock"
	// MaxControlLineBytes bounds one JSON-line IPC request or response frame.
	MaxControlLineBytes = 1 << 20
	// MaxTunnelHeaderBytes bounds the single-line JSON tunnel handshake response.
	MaxTunnelHeaderBytes = 8192
)

var (
	// ErrHelperNotInstalled indicates no local privileged helper endpoint exists.
	ErrHelperNotInstalled = errors.New("privileged helper is not installed")
	// ErrHelperUnavailable indicates the helper endpoint exists but did not respond cleanly.
	ErrHelperUnavailable = errors.New("privileged helper is unavailable")
)

// HelperError carries a structured rejection code from the local privileged helper.
type HelperError struct {
	Code    string
	Message string
}

func (e *HelperError) Error() string {
	if e.Message != "" {
		return e.Code + ": " + e.Message
	}
	return e.Code
}

// Capabilities matches the frozen PrivilegedHelperCapabilities schema.
type Capabilities struct {
	ElevatedWindows     bool `json:"elevated_windows"`
	UACSecureDesktop    bool `json:"uac_secure_desktop"`
	LockScreen          bool `json:"lock_screen"`
	SendSAS             bool `json:"send_sas"`
	SecurityAgent       bool `json:"security_agent"`
	ScreenSharingBridge bool `json:"screen_sharing_bridge"`
}

// ActiveSession matches the frozen PrivilegedHelperActiveSession schema.
type ActiveSession struct {
	Active         bool       `json:"active"`
	SessionID      string     `json:"session_id,omitempty"`
	PhoneID        string     `json:"phone_id,omitempty"`
	PhoneName      string     `json:"phone_name,omitempty"`
	DesktopContext string     `json:"desktop_context,omitempty"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
}

// AuthorizedPhone describes one phone registered in the root/SYSTEM trust store.
type AuthorizedPhone struct {
	PhoneID           string    `json:"phone_id"`
	PhoneName         string    `json:"phone_name"`
	PubkeyFingerprint string    `json:"pubkey_fingerprint"`
	AuthorizedAt      time.Time `json:"authorized_at"`
}

// HelperStatus matches the frozen PrivilegedHelperStatus schema.
type HelperStatus struct {
	ComputerID              string            `json:"computer_id"`
	Platform                string            `json:"platform"`
	Mode                    string            `json:"mode"`
	State                   string            `json:"state"`
	VerifierMode            string            `json:"verifier_mode"`
	HelperVersion           string            `json:"helper_version"`
	ProtocolVersion         int               `json:"protocol_version"`
	ProtocolCompatible      bool              `json:"protocol_compatible"`
	EnabledByUser           bool              `json:"enabled_by_user"`
	AuthorizedPhoneCount    int               `json:"authorized_phone_count"`
	CurrentPhoneAuthorized  bool              `json:"current_phone_authorized"`
	HelperStaticPubkeyB64   string            `json:"helper_static_pubkey_b64,omitempty"`
	HelperPubkeyFingerprint string            `json:"helper_pubkey_fingerprint,omitempty"`
	Capabilities            Capabilities      `json:"capabilities"`
	ActiveSession           ActiveSession     `json:"active_session"`
	ActionRequired          *string           `json:"action_required"`
	DetailCode              string            `json:"detail_code,omitempty"`
	AuthorizedPhones        []AuthorizedPhone `json:"authorized_phones,omitempty"`
}

// AuditEntry matches one hash-chained audit.jsonl record.
type AuditEntry struct {
	Seq            int64     `json:"seq"`
	Timestamp      time.Time `json:"timestamp"`
	Event          string    `json:"event"`
	PhoneID        string    `json:"phone_id,omitempty"`
	PhoneName      string    `json:"phone_name,omitempty"`
	SessionID      string    `json:"session_id,omitempty"`
	DesktopContext string    `json:"desktop_context,omitempty"`
	Reason         string    `json:"reason,omitempty"`
	CallerPID      *int      `json:"caller_pid,omitempty"`
	CallerPath     string    `json:"caller_path,omitempty"`
	PrevHash       string    `json:"prev_hash"`
	EntryHash      string    `json:"entry_hash"`
}

// AuditPage matches PrivilegedHelperAuditPage.
type AuditPage struct {
	Items      []AuditEntry `json:"items"`
	ChainValid bool         `json:"chain_valid"`
}

// ControlRequest is the single-line JSON request sent by TeamHub over local IPC.
type ControlRequest struct {
	Op         string `json:"op"`
	ComputerID string `json:"computer_id,omitempty"`
	PhoneID    string `json:"phone_id,omitempty"`
	RoomID     string `json:"room_id,omitempty"`
	TakeoverID string `json:"takeover_id,omitempty"`
	Trigger    string `json:"trigger,omitempty"`
	SessionID  string `json:"session_id,omitempty"`
	Enabled    *bool  `json:"enabled,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// ControlResponse is the single-line JSON reply returned by the helper over local IPC.
type ControlResponse struct {
	OK      bool          `json:"ok"`
	Code    string        `json:"code,omitempty"`
	Message string        `json:"message,omitempty"`
	Status  *HelperStatus `json:"status,omitempty"`
	Audit   *AuditPage    `json:"audit,omitempty"`
}

// TunnelOpenRequest carries metadata TeamHub forwards when opening an opaque tunnel stream.
type TunnelOpenRequest struct {
	ComputerID string
	RoomID     string
	TakeoverID string
	Trigger    string
}

// NotInstalledStatus constructs the graceful fallback status returned when no
// privileged helper is installed on this host.
func NotInstalledStatus(computerID string) HelperStatus {
	action := "install"
	return HelperStatus{
		ComputerID:         computerID,
		Platform:           hostPlatform(),
		Mode:               "none",
		State:              "not_installed",
		VerifierMode:       "none",
		HelperVersion:      "",
		ProtocolVersion:    0,
		ProtocolCompatible: false,
		EnabledByUser:      false,
		ActionRequired:     &action,
	}
}

func hostPlatform() string {
	switch runtime.GOOS {
	case "darwin":
		return "darwin"
	case "windows":
		return "windows"
	default:
		return "linux"
	}
}
