package proto

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
)

// InnerFrameType identifies one encrypted payload frame carried inside the
// nested Noise_IK transport stream.
type InnerFrameType byte

const (
	FrameVideoChunk       InnerFrameType = 0x01
	FramePointerEvent     InnerFrameType = 0x02
	FrameKeyEvent         InnerFrameType = 0x03
	FrameTextInput        InnerFrameType = 0x04
	FrameSendSAS          InnerFrameType = 0x05
	FrameRFBAuthChallenge InnerFrameType = 0x06
	FrameRFBAuthResponse  InnerFrameType = 0x07
	FrameSessionState     InnerFrameType = 0x08
	FrameHeartbeat        InnerFrameType = 0x09
	FrameClose            InnerFrameType = 0x0A
)

// VideoCodec identifies the image codec carried by 0x01 video_frame_chunk.
type VideoCodec uint8

const (
	VideoCodecJPEG VideoCodec = 1
	VideoCodecWebP VideoCodec = 2
)

// DesktopContextCode identifies the host desktop context in binary video headers.
type DesktopContextCode uint8

const (
	DesktopContextDefault       DesktopContextCode = 0
	DesktopContextWinlogon      DesktopContextCode = 1
	DesktopContextLockScreen    DesktopContextCode = 2
	DesktopContextSecurityAgent DesktopContextCode = 3
)

const (
	// VideoFlagCursorVisible marks bit 0 of the video chunk header flags byte.
	VideoFlagCursorVisible uint8 = 1 << 0
)

var (
	// ErrInvalidFrameLength reports a zero or oversized length-prefixed Noise frame.
	ErrInvalidFrameLength = errors.New("invalid Noise frame length")
	// ErrMalformedInnerFrame reports an inner plaintext failing header validation.
	ErrMalformedInnerFrame = errors.New("malformed inner transport frame")
	// ErrForbiddenSASKeyEvent rejects Ctrl+Alt+Del sent via key_event instead of send_sas.
	ErrForbiddenSASKeyEvent = errors.New("Ctrl+Alt+Del must use send_sas frame")
)

// InnerFrame is one decoded inner Noise transport frame.
type InnerFrame struct {
	Type    InnerFrameType
	Seq     uint64
	Payload []byte
}

// Valid reports whether t is a known frozen V1 frame type.
func (t InnerFrameType) Valid() bool {
	return t >= FrameVideoChunk && t <= FrameClose
}

// ReadLengthPrefixed reads one 2-byte big-endian length-prefixed Noise message.
func ReadLengthPrefixed(r io.Reader) ([]byte, error) {
	var lenBuf [2]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint16(lenBuf[:]))
	if n == 0 || n > MaxNoiseMessageBytes {
		return nil, ErrInvalidFrameLength
	}
	msg := make([]byte, n)
	if _, err := io.ReadFull(r, msg); err != nil {
		return nil, err
	}
	return msg, nil
}

// WriteLengthPrefixed writes one 2-byte big-endian length-prefixed Noise message.
func WriteLengthPrefixed(w io.Writer, msg []byte) error {
	if len(msg) == 0 || len(msg) > MaxNoiseMessageBytes {
		return ErrInvalidFrameLength
	}
	buf := make([]byte, 2+len(msg))
	binary.BigEndian.PutUint16(buf[:2], uint16(len(msg)))
	copy(buf[2:], msg)
	_, err := w.Write(buf)
	return err
}

// EncodeInnerFrame serializes the 9-byte transport header + payload.
func EncodeInnerFrame(kind InnerFrameType, seq uint64, payload []byte) ([]byte, error) {
	if !kind.Valid() {
		return nil, fmt.Errorf("%w: unknown type 0x%02x", ErrMalformedInnerFrame, byte(kind))
	}
	if seq == 0 {
		return nil, fmt.Errorf("%w: sequence must start at 1", ErrMalformedInnerFrame)
	}
	if len(payload) > MaxInnerPayloadBytes {
		return nil, fmt.Errorf("%w: payload %d exceeds %d", ErrMalformedInnerFrame, len(payload), MaxInnerPayloadBytes)
	}
	out := make([]byte, TransportHeaderBytes+len(payload))
	out[0] = byte(kind)
	binary.BigEndian.PutUint64(out[1:TransportHeaderBytes], seq)
	copy(out[TransportHeaderBytes:], payload)
	return out, nil
}

// DecodeInnerFrame parses a decrypted Noise transport plaintext into an InnerFrame.
func DecodeInnerFrame(plaintext []byte) (InnerFrame, error) {
	if len(plaintext) < TransportHeaderBytes {
		return InnerFrame{}, ErrMalformedInnerFrame
	}
	kind := InnerFrameType(plaintext[0])
	if !kind.Valid() {
		return InnerFrame{}, fmt.Errorf("%w: unknown type 0x%02x", ErrMalformedInnerFrame, plaintext[0])
	}
	seq := binary.BigEndian.Uint64(plaintext[1:TransportHeaderBytes])
	if seq == 0 {
		return InnerFrame{}, fmt.Errorf("%w: zero sequence", ErrMalformedInnerFrame)
	}
	return InnerFrame{
		Type:    kind,
		Seq:     seq,
		Payload: append([]byte(nil), plaintext[TransportHeaderBytes:]...),
	}, nil
}

// VideoFrameChunkHeader is the 24-byte big-endian binary header for 0x01 chunks.
type VideoFrameChunkHeader struct {
	FrameID    uint32
	ChunkIdx   uint16
	ChunkTotal uint16
	LogicalW   uint16
	LogicalH   uint16
	ScaleX100  uint16
	Codec      VideoCodec
	Context    DesktopContextCode
	Flags      uint8
}

// DesktopContextString maps binary context codes to wire enum strings.
func (c DesktopContextCode) String() string {
	switch c {
	case DesktopContextWinlogon:
		return "winlogon"
	case DesktopContextLockScreen:
		return "lock_screen"
	case DesktopContextSecurityAgent:
		return "security_agent"
	default:
		return "default"
	}
}

// ParseDesktopContextCode maps wire enum strings to binary context codes.
func ParseDesktopContextCode(s string) DesktopContextCode {
	switch s {
	case "winlogon":
		return DesktopContextWinlogon
	case "lock_screen":
		return DesktopContextLockScreen
	case "security_agent":
		return DesktopContextSecurityAgent
	default:
		return DesktopContextDefault
	}
}

// EncodeVideoChunk packs one 24-byte video chunk header + raw image bytes.
func EncodeVideoChunk(hdr VideoFrameChunkHeader, imageSlice []byte) ([]byte, error) {
	if hdr.ChunkTotal == 0 || hdr.ChunkIdx >= hdr.ChunkTotal {
		return nil, fmt.Errorf("%w: invalid chunk index %d/%d", ErrMalformedInnerFrame, hdr.ChunkIdx, hdr.ChunkTotal)
	}
	if len(imageSlice) == 0 || len(imageSlice) > MaxVideoChunkPayloadBytes {
		return nil, fmt.Errorf("%w: video chunk slice size %d out of range", ErrMalformedInnerFrame, len(imageSlice))
	}
	out := make([]byte, VideoChunkHeaderBytes+len(imageSlice))
	binary.BigEndian.PutUint32(out[0:4], hdr.FrameID)
	binary.BigEndian.PutUint16(out[4:6], hdr.ChunkIdx)
	binary.BigEndian.PutUint16(out[6:8], hdr.ChunkTotal)
	binary.BigEndian.PutUint16(out[8:10], hdr.LogicalW)
	binary.BigEndian.PutUint16(out[10:12], hdr.LogicalH)
	binary.BigEndian.PutUint16(out[12:14], hdr.ScaleX100)
	out[14] = byte(hdr.Codec)
	out[15] = byte(hdr.Context)
	out[16] = hdr.Flags
	// Bytes 17..23 stay zero-filled (reserved).
	copy(out[VideoChunkHeaderBytes:], imageSlice)
	return out, nil
}

// DecodeVideoChunk parses a 0x01 video_frame_chunk payload.
func DecodeVideoChunk(payload []byte) (VideoFrameChunkHeader, []byte, error) {
	if len(payload) <= VideoChunkHeaderBytes {
		return VideoFrameChunkHeader{}, nil, ErrMalformedInnerFrame
	}
	hdr := VideoFrameChunkHeader{
		FrameID:    binary.BigEndian.Uint32(payload[0:4]),
		ChunkIdx:   binary.BigEndian.Uint16(payload[4:6]),
		ChunkTotal: binary.BigEndian.Uint16(payload[6:8]),
		LogicalW:   binary.BigEndian.Uint16(payload[8:10]),
		LogicalH:   binary.BigEndian.Uint16(payload[10:12]),
		ScaleX100:  binary.BigEndian.Uint16(payload[12:14]),
		Codec:      VideoCodec(payload[14]),
		Context:    DesktopContextCode(payload[15]),
		Flags:      payload[16],
	}
	if hdr.ChunkTotal == 0 || hdr.ChunkIdx >= hdr.ChunkTotal {
		return VideoFrameChunkHeader{}, nil, ErrMalformedInnerFrame
	}
	if hdr.Codec != VideoCodecJPEG && hdr.Codec != VideoCodecWebP {
		return VideoFrameChunkHeader{}, nil, ErrMalformedInnerFrame
	}
	slice := payload[VideoChunkHeaderBytes:]
	if len(slice) > MaxVideoChunkPayloadBytes {
		return VideoFrameChunkHeader{}, nil, ErrMalformedInnerFrame
	}
	return hdr, slice, nil
}

// ChunkVideoFrame splits an encoded JPEG/WebP frame into <=60 KiB 0x01 chunk payloads.
func ChunkVideoFrame(hdr VideoFrameChunkHeader, imageBytes []byte) ([][]byte, error) {
	if len(imageBytes) == 0 {
		return nil, fmt.Errorf("%w: empty video frame", ErrMalformedInnerFrame)
	}
	total := (len(imageBytes) + MaxVideoChunkPayloadBytes - 1) / MaxVideoChunkPayloadBytes
	if total > 0xFFFF {
		return nil, fmt.Errorf("%w: video frame too large (%d chunks)", ErrMalformedInnerFrame, total)
	}
	chunks := make([][]byte, 0, total)
	for i := 0; i < total; i++ {
		start := i * MaxVideoChunkPayloadBytes
		end := min(start+MaxVideoChunkPayloadBytes, len(imageBytes))
		chunkHdr := hdr
		chunkHdr.ChunkIdx = uint16(i)
		chunkHdr.ChunkTotal = uint16(total)
		encoded, err := EncodeVideoChunk(chunkHdr, imageBytes[start:end])
		if err != nil {
			return nil, err
		}
		chunks = append(chunks, encoded)
	}
	return chunks, nil
}

// VideoFrameReassembler reassembles incoming 0x01 video chunks and drops stale
// incomplete frames whenever a newer frame_id arrives.
type VideoFrameReassembler struct {
	hasActive bool
	frameID   uint32
	hdr       VideoFrameChunkHeader
	chunks    [][]byte
	received  int
}

// Add ingests one 0x01 chunk payload and returns the complete frame bytes when finished.
func (r *VideoFrameReassembler) Add(payload []byte) (VideoFrameChunkHeader, []byte, bool, error) {
	hdr, slice, err := DecodeVideoChunk(payload)
	if err != nil {
		return VideoFrameChunkHeader{}, nil, false, err
	}
	if !r.hasActive || hdr.FrameID > r.frameID {
		r.hasActive = true
		r.frameID = hdr.FrameID
		r.hdr = hdr
		r.chunks = make([][]byte, hdr.ChunkTotal)
		r.received = 0
	} else if hdr.FrameID < r.frameID {
		// Drop stale frame chunk.
		return VideoFrameChunkHeader{}, nil, false, nil
	} else if int(hdr.ChunkTotal) != len(r.chunks) {
		return VideoFrameChunkHeader{}, nil, false, ErrMalformedInnerFrame
	}
	if r.chunks[hdr.ChunkIdx] == nil {
		r.chunks[hdr.ChunkIdx] = append([]byte(nil), slice...)
		r.received++
	}
	if r.received < len(r.chunks) {
		return VideoFrameChunkHeader{}, nil, false, nil
	}
	totalLen := 0
	for _, c := range r.chunks {
		totalLen += len(c)
	}
	out := make([]byte, 0, totalLen)
	for _, c := range r.chunks {
		out = append(out, c...)
	}
	completedHdr := r.hdr
	r.chunks = nil
	r.received = 0
	r.hasActive = false
	return completedHdr, out, true, nil
}

// PointerEvent is the JSON payload for 0x02 pointer_event.
type PointerEvent struct {
	Action string  `json:"action"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	DeltaX int     `json:"delta_x,omitempty"`
	DeltaY int     `json:"delta_y,omitempty"`
}

// Validate checks normalized coordinate bounds and allowed actions.
func (e PointerEvent) Validate() error {
	switch e.Action {
	case "move", "down", "up", "click", "double_click", "right_click", "scroll":
	default:
		return fmt.Errorf("invalid pointer action %q", e.Action)
	}
	if e.X < 0 || e.X > 1 || e.Y < 0 || e.Y > 1 {
		return errors.New("pointer coordinates must be normalized in [0, 1]")
	}
	return nil
}

// KeyEvent is the JSON payload for 0x03 key_event.
type KeyEvent struct {
	Action    string   `json:"action"`
	Key       string   `json:"key"`
	Code      string   `json:"code,omitempty"`
	Modifiers []string `json:"modifiers,omitempty"`
}

// Validate enforces allowed key actions and blocks Ctrl+Alt+Del (must use 0x05 send_sas).
func (e KeyEvent) Validate() error {
	switch e.Action {
	case "down", "up", "press":
	default:
		return fmt.Errorf("invalid key action %q", e.Action)
	}
	if strings.TrimSpace(e.Key) == "" || len(e.Key) > 64 {
		return errors.New("invalid key value")
	}
	var hasCtrl, hasAlt bool
	for _, mod := range e.Modifiers {
		switch mod {
		case "shift", "meta":
		case "ctrl":
			hasCtrl = true
		case "alt":
			hasAlt = true
		default:
			return fmt.Errorf("invalid key modifier %q", mod)
		}
	}
	if hasCtrl && hasAlt && (strings.EqualFold(e.Key, "Delete") || strings.EqualFold(e.Code, "Delete")) {
		return ErrForbiddenSASKeyEvent
	}
	return nil
}

// TextInput is the JSON payload for 0x04 text_input.
type TextInput struct {
	Text   string `json:"text"`
	Secret bool   `json:"secret,omitempty"`
}

// RFBAuthChallenge is the JSON payload for 0x06 rfb_auth_challenge (macOS B-2A).
type RFBAuthChallenge struct {
	AuthKind    string `json:"auth_kind"`
	AccountHint string `json:"account_hint,omitempty"`
	Attempt     int    `json:"attempt"`
	MaxAttempts int    `json:"max_attempts"`
}

// RFBAuthResponse is the JSON payload for 0x07 rfb_auth_response (macOS B-2A).
// Callers should parse via DecodeRFBAuthResponseBytes when handling credentials
// so sensitive password bytes are cleared immediately after use.
type RFBAuthResponse struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// SessionStateEvent is the JSON payload for 0x08 session_state.
type SessionStateEvent struct {
	State             string `json:"state"`
	DesktopContext    string `json:"desktop_context,omitempty"`
	Reason            string `json:"reason,omitempty"`
	RemainingSec      int    `json:"remaining_sec,omitempty"`
	AttemptsRemaining *int   `json:"attempts_remaining,omitempty"`
}

// HeartbeatEvent is the JSON payload for 0x09 heartbeat.
type HeartbeatEvent struct {
	TSMs int64 `json:"ts_ms"`
}

// CloseEvent is the JSON payload for 0x0A close.
type CloseEvent struct {
	Reason string `json:"reason"`
}
