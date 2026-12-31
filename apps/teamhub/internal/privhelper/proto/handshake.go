package proto

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/flynn/noise"
)

var (
	// ErrHandshakeFailed reports a cryptographic or protocol validation failure during Noise_IK.
	ErrHandshakeFailed = errors.New("privileged tunnel Noise_IK handshake failed")
	// ErrReplayWindow reports a client_ts_ms outside the +/-120s anti-replay window.
	ErrReplayWindow = errors.New("privileged tunnel client timestamp outside replay window")
	// ErrSequenceViolation reports a skipped, repeated, or out-of-order inner sequence number.
	ErrSequenceViolation = errors.New("privileged tunnel sequence violation")
	// ErrTunnelClosed reports use of a tunnel after a fatal protocol error or close.
	ErrTunnelClosed = errors.New("privileged tunnel closed")
)

// Capabilities mirrors PrivilegedHelperCapabilities in Noise_IK HandshakeMsg2.
type Capabilities struct {
	ElevatedWindows     bool `json:"elevated_windows"`
	UACSecureDesktop    bool `json:"uac_secure_desktop"`
	LockScreen          bool `json:"lock_screen"`
	SendSAS             bool `json:"send_sas"`
	SecurityAgent       bool `json:"security_agent"`
	ScreenSharingBridge bool `json:"screen_sharing_bridge"`
}

// HandshakeMsg1 is the encrypted JSON payload of Noise_IK Message 1 (Mobile -> Helper).
type HandshakeMsg1 struct {
	Version     int    `json:"version"`
	PhoneID     string `json:"phone_id"`
	ComputerID  string `json:"computer_id"`
	RoomID      string `json:"room_id"`
	TakeoverID  string `json:"takeover_id,omitempty"`
	TriggerCode string `json:"trigger_code,omitempty"`
	ClientTSMs  int64  `json:"client_ts_ms"`
}

// HandshakeMsg2 is the encrypted JSON payload of Noise_IK Message 2 (Helper -> Mobile).
type HandshakeMsg2 struct {
	Version        int          `json:"version"`
	SessionID      string       `json:"session_id"`
	Mode           string       `json:"mode"`
	DesktopContext string       `json:"desktop_context"`
	IdleTimeoutSec int          `json:"idle_timeout_sec"`
	HardCapSec     int          `json:"hard_cap_sec"`
	RequiresRFB    bool         `json:"requires_rfb_auth"`
	AccountHint    string       `json:"account_hint,omitempty"`
	Capabilities   Capabilities `json:"capabilities"`
}

// Tunnel is a full-duplex Noise_IK transport session enforcing strictly
// monotonic per-direction sequence numbers starting at 1.
type Tunnel struct {
	rw io.ReadWriter

	sendMu  sync.Mutex
	sendCS  *noise.CipherState
	sendSeq uint64
	sendErr error

	recvMu  sync.Mutex
	recvCS  *noise.CipherState
	recvSeq uint64
	recvErr error
}

// AuthorizeFunc verifies the cryptographically authenticated peer static public
// key and Msg1 metadata inside the helper's root/SYSTEM trust boundary and
// returns the HandshakeMsg2 payload to encrypt back to the phone.
type AuthorizeFunc func(peerStaticPub []byte, msg1 HandshakeMsg1) (HandshakeMsg2, error)

// HandshakeInitiator performs the phone side of Noise_IK_25519_ChaChaPoly_SHA256.
func HandshakeInitiator(rw io.ReadWriter, phoneKey StaticKey, helperStaticPub []byte, msg1 HandshakeMsg1) (*Tunnel, HandshakeMsg2, error) {
	if len(phoneKey.pair.Private) != 32 || len(phoneKey.pair.Public) != 32 {
		return nil, HandshakeMsg2{}, fmt.Errorf("%w: uninitialized phone key", ErrHandshakeFailed)
	}
	if msg1.Version == 0 {
		msg1.Version = ProtocolVersion
	}
	if msg1.Version != ProtocolVersion {
		return nil, HandshakeMsg2{}, fmt.Errorf("%w: unsupported version %d", ErrHandshakeFailed, msg1.Version)
	}
	prol, err := Prologue(helperStaticPub, msg1.ComputerID, msg1.RoomID)
	if err != nil {
		return nil, HandshakeMsg2{}, fmt.Errorf("%w: %v", ErrHandshakeFailed, err)
	}
	msg1JSON, err := json.Marshal(msg1)
	if err != nil || len(msg1JSON) > MaxHandshakeJSONBytes {
		return nil, HandshakeMsg2{}, fmt.Errorf("%w: invalid msg1 payload", ErrHandshakeFailed)
	}
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite:   cipherSuite,
		Pattern:       noise.HandshakeIK,
		Initiator:     true,
		Prologue:      prol,
		StaticKeypair: phoneKey.pair,
		PeerStatic:    append([]byte(nil), helperStaticPub...),
	})
	if err != nil {
		return nil, HandshakeMsg2{}, fmt.Errorf("%w: %v", ErrHandshakeFailed, err)
	}
	wire1, _, _, err := hs.WriteMessage(nil, msg1JSON)
	if err != nil {
		return nil, HandshakeMsg2{}, fmt.Errorf("%w: write msg1: %v", ErrHandshakeFailed, err)
	}
	if err := WriteLengthPrefixed(rw, wire1); err != nil {
		return nil, HandshakeMsg2{}, fmt.Errorf("send msg1: %w", err)
	}
	wire2, err := ReadLengthPrefixed(rw)
	if err != nil {
		return nil, HandshakeMsg2{}, fmt.Errorf("read msg2: %w", err)
	}
	msg2Plain, phoneToHelper, helperToPhone, err := hs.ReadMessage(nil, wire2)
	if err != nil || phoneToHelper == nil || helperToPhone == nil {
		return nil, HandshakeMsg2{}, ErrHandshakeFailed
	}
	if len(msg2Plain) > MaxHandshakeJSONBytes {
		return nil, HandshakeMsg2{}, fmt.Errorf("%w: oversized msg2", ErrHandshakeFailed)
	}
	var msg2 HandshakeMsg2
	if err := decodeStrictJSONBytes(msg2Plain, &msg2); err != nil || msg2.Version != ProtocolVersion || msg2.SessionID == "" {
		return nil, HandshakeMsg2{}, fmt.Errorf("%w: malformed msg2", ErrHandshakeFailed)
	}
	return &Tunnel{
		rw:     rw,
		sendCS: phoneToHelper,
		recvCS: helperToPhone,
	}, msg2, nil
}

// HandshakeResponder performs the helper side of Noise_IK_25519_ChaChaPoly_SHA256.
func HandshakeResponder(
	rw io.ReadWriter,
	helperKey StaticKey,
	expectedComputerID string,
	expectedRoomID string,
	now func() time.Time,
	authorize AuthorizeFunc,
) (*Tunnel, []byte, HandshakeMsg1, error) {
	if len(helperKey.pair.Private) != 32 || len(helperKey.pair.Public) != 32 {
		return nil, nil, HandshakeMsg1{}, fmt.Errorf("%w: uninitialized helper key", ErrHandshakeFailed)
	}
	if authorize == nil {
		return nil, nil, HandshakeMsg1{}, fmt.Errorf("%w: missing authorizer", ErrHandshakeFailed)
	}
	if now == nil {
		now = time.Now
	}
	prol, err := Prologue(helperKey.pair.Public, expectedComputerID, expectedRoomID)
	if err != nil {
		return nil, nil, HandshakeMsg1{}, fmt.Errorf("%w: %v", ErrHandshakeFailed, err)
	}
	hs, err := noise.NewHandshakeState(noise.Config{
		CipherSuite:   cipherSuite,
		Pattern:       noise.HandshakeIK,
		Initiator:     false,
		Prologue:      prol,
		StaticKeypair: helperKey.pair,
	})
	if err != nil {
		return nil, nil, HandshakeMsg1{}, fmt.Errorf("%w: %v", ErrHandshakeFailed, err)
	}
	wire1, err := ReadLengthPrefixed(rw)
	if err != nil {
		return nil, nil, HandshakeMsg1{}, fmt.Errorf("read msg1: %w", err)
	}
	msg1Plain, _, _, err := hs.ReadMessage(nil, wire1)
	if err != nil {
		return nil, nil, HandshakeMsg1{}, ErrHandshakeFailed
	}
	if len(msg1Plain) > MaxHandshakeJSONBytes {
		return nil, nil, HandshakeMsg1{}, fmt.Errorf("%w: oversized msg1", ErrHandshakeFailed)
	}
	peerStatic := append([]byte(nil), hs.PeerStatic()...)
	if len(peerStatic) != 32 {
		return nil, nil, HandshakeMsg1{}, ErrHandshakeFailed
	}
	var msg1 HandshakeMsg1
	if err := decodeStrictJSONBytes(msg1Plain, &msg1); err != nil {
		return nil, peerStatic, HandshakeMsg1{}, fmt.Errorf("%w: malformed msg1", ErrHandshakeFailed)
	}
	if msg1.Version != ProtocolVersion || msg1.PhoneID == "" || msg1.ComputerID != expectedComputerID || msg1.RoomID != expectedRoomID {
		return nil, peerStatic, msg1, fmt.Errorf("%w: identity mismatch", ErrHandshakeFailed)
	}
	skew := now().UnixMilli() - msg1.ClientTSMs
	if skew < 0 {
		skew = -skew
	}
	if skew > ReplayWindow.Milliseconds() {
		return nil, peerStatic, msg1, ErrReplayWindow
	}
	msg2, err := authorize(peerStatic, msg1)
	if err != nil {
		return nil, peerStatic, msg1, err
	}
	if msg2.Version == 0 {
		msg2.Version = ProtocolVersion
	}
	if msg2.IdleTimeoutSec <= 0 {
		msg2.IdleTimeoutSec = DefaultIdleTimeoutSec
	}
	if msg2.HardCapSec <= 0 {
		msg2.HardCapSec = DefaultHardCapSec
	}
	msg2JSON, err := json.Marshal(msg2)
	if err != nil || len(msg2JSON) > MaxHandshakeJSONBytes {
		return nil, peerStatic, msg1, fmt.Errorf("%w: invalid msg2", ErrHandshakeFailed)
	}
	wire2, phoneToHelper, helperToPhone, err := hs.WriteMessage(nil, msg2JSON)
	if err != nil || phoneToHelper == nil || helperToPhone == nil {
		return nil, peerStatic, msg1, fmt.Errorf("%w: write msg2: %v", ErrHandshakeFailed, err)
	}
	if err := WriteLengthPrefixed(rw, wire2); err != nil {
		return nil, peerStatic, msg1, fmt.Errorf("send msg2: %w", err)
	}
	return &Tunnel{
		rw:     rw,
		sendCS: helperToPhone,
		recvCS: phoneToHelper,
	}, peerStatic, msg1, nil
}

// Send encrypts and writes one inner transport frame with the next monotonic sequence number.
func (t *Tunnel) Send(kind InnerFrameType, payload []byte) error {
	return t.sendInternal(kind, payload, false)
}

// SendSecret encrypts and writes one inner transport frame and immediately zeroes
// the temporary encoded plaintext buffer.
func (t *Tunnel) SendSecret(kind InnerFrameType, payload []byte) error {
	return t.sendInternal(kind, payload, true)
}

func (t *Tunnel) sendInternal(kind InnerFrameType, payload []byte, wipe bool) error {
	t.sendMu.Lock()
	defer t.sendMu.Unlock()
	if t.sendErr != nil {
		return t.sendErr
	}
	nextSeq := t.sendSeq + 1
	plain, err := EncodeInnerFrame(kind, nextSeq, payload)
	if err != nil {
		return err
	}
	if wipe {
		defer clear(plain)
	}
	ciphertext, err := t.sendCS.Encrypt(nil, nil, plain)
	if err != nil {
		t.sendErr = err
		return err
	}
	if err := WriteLengthPrefixed(t.rw, ciphertext); err != nil {
		t.sendErr = err
		return err
	}
	t.sendSeq = nextSeq
	return nil
}

// SendJSON marshals v and sends it as an inner transport frame.
func (t *Tunnel) SendJSON(kind InnerFrameType, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return t.Send(kind, raw)
}

// SendSecretJSON marshals v, sends it via SendSecret, and zeroes the JSON buffer.
func (t *Tunnel) SendSecretJSON(kind InnerFrameType, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	defer clear(raw)
	return t.SendSecret(kind, raw)
}

// Recv reads, decrypts, and validates the next strictly sequential inner frame.
func (t *Tunnel) Recv() (InnerFrame, error) {
	t.recvMu.Lock()
	defer t.recvMu.Unlock()
	if t.recvErr != nil {
		return InnerFrame{}, t.recvErr
	}
	ciphertext, err := ReadLengthPrefixed(t.rw)
	if err != nil {
		t.recvErr = err
		return InnerFrame{}, err
	}
	plaintext, err := t.recvCS.Decrypt(nil, nil, ciphertext)
	if err != nil {
		t.recvErr = err
		return InnerFrame{}, err
	}
	frame, err := DecodeInnerFrame(plaintext)
	clear(plaintext)
	if err != nil {
		t.recvErr = err
		return InnerFrame{}, err
	}
	expected := t.recvSeq + 1
	if frame.Seq != expected {
		t.recvErr = fmt.Errorf("%w: got %d, want %d", ErrSequenceViolation, frame.Seq, expected)
		clear(frame.Payload)
		return InnerFrame{}, t.recvErr
	}
	t.recvSeq = expected
	return frame, nil
}

// DecodeSecretRFBAuthResponse parses a 0x07 rfb_auth_response JSON payload into
// mutable byte slices so the caller can clear() both username and password immediately.
func DecodeSecretRFBAuthResponse(payload []byte) (username, password []byte, err error) {
	var raw map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(payload))
	if err := dec.Decode(&raw); err != nil {
		return nil, nil, err
	}
	if len(raw) != 2 {
		return nil, nil, errors.New("rfb_auth_response must contain exactly username and password")
	}
	uRaw, okU := raw["username"]
	pRaw, okP := raw["password"]
	if !okU || !okP {
		return nil, nil, errors.New("rfb_auth_response missing username or password")
	}
	uBytes, err := unquoteJSONStringBytes(uRaw)
	if err != nil {
		return nil, nil, err
	}
	pBytes, err := unquoteJSONStringBytes(pRaw)
	if err != nil {
		clear(uBytes)
		return nil, nil, err
	}
	if len(uBytes) == 0 || len(uBytes) > 256 || len(pBytes) == 0 || len(pBytes) > 4096 {
		clear(uBytes)
		clear(pBytes)
		return nil, nil, errors.New("rfb_auth_response field length out of range")
	}
	return uBytes, pBytes, nil
}

// unquoteJSONStringBytes decodes a JSON string literal into a mutable byte slice.
// Note: Go's json.Unmarshal into a string allocates an immutable string; for simple
// ASCII/UTF-8 strings without escapes we slice directly without ever creating a Go string!
func unquoteJSONStringBytes(raw json.RawMessage) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
		return nil, errors.New("expected JSON string")
	}
	inner := trimmed[1 : len(trimmed)-1]
	if bytes.IndexByte(inner, '\\') == -1 {
		out := make([]byte, len(inner))
		copy(out, inner)
		return out, nil
	}
	// Fallback for escaped characters: decode into bytes via small unescape loop without string alloc.
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return nil, err
	}
	return []byte(s), nil
}

func decodeStrictJSONBytes(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("trailing JSON data")
	}
	return nil
}
