// Package proto implements the nested Noise_IK_25519_ChaChaPoly_SHA256
// handshake and inner binary/JSON transport framing shared between the
// privileged remote helper and paired mobile clients.
package proto

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/flynn/noise"
	"golang.org/x/crypto/curve25519"
)

const (
	// ProtocolVersion is the frozen V1 wire protocol version.
	ProtocolVersion = 1

	// ProtocolProloguePrefix binds every inner Noise_IK handshake transcript
	// to the privileged helper domain, distinct from the outer mobile gateway.
	ProtocolProloguePrefix = "linger-priv-helper/1"

	// MaxNoiseMessageBytes is the Noise specification maximum message size.
	MaxNoiseMessageBytes = 65535
	// NoiseTagBytes is the ChaCha20-Poly1305 authentication tag length.
	NoiseTagBytes = 16
	// MaxInnerPlaintextBytes is the largest plaintext carried in one Noise transport frame.
	MaxInnerPlaintextBytes = MaxNoiseMessageBytes - NoiseTagBytes
	// TransportHeaderBytes is inner_type (1B) + seq (8B uint64 BE).
	TransportHeaderBytes = 9
	// MaxInnerPayloadBytes is the largest payload inside one transport frame.
	MaxInnerPayloadBytes = MaxInnerPlaintextBytes - TransportHeaderBytes

	// VideoChunkHeaderBytes is the fixed binary header prepended to 0x01 video chunks.
	VideoChunkHeaderBytes = 24
	// MaxVideoChunkPayloadBytes caps each encoded image slice at 60 KiB.
	MaxVideoChunkPayloadBytes = 60 * 1024

	// MaxHandshakeJSONBytes caps handshake Msg1/Msg2 encrypted JSON payloads.
	MaxHandshakeJSONBytes = 1024

	// ReplayWindow bounds client_ts_ms skew against helper wall clock.
	ReplayWindow = 120 * time.Second

	// DefaultIdleTimeoutSec is the default privileged session idle cutoff (5 minutes).
	DefaultIdleTimeoutSec = 300
	// DefaultHardCapSec is the default privileged session absolute maximum duration (15 minutes).
	DefaultHardCapSec = 900
	// HeartbeatInterval is the expected interval for bidirectional 0x09 heartbeats.
	HeartbeatInterval = 10 * time.Second
	// SilenceTimeout is the liveness deadline before automatic disconnect.
	SilenceTimeout = 30 * time.Second
)

var cipherSuite = noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashSHA256)

// StaticKey holds a 32-byte X25519 key pair used for Noise_IK authentication.
type StaticKey struct {
	pair noise.DHKey
}

// GenerateStaticKey generates a fresh random X25519 static key pair.
func GenerateStaticKey() (StaticKey, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return StaticKey{}, fmt.Errorf("generate static key: %w", err)
	}
	defer clear(secret)
	return NewStaticKey(secret)
}

// NewStaticKey builds an X25519 static key pair from a 32-byte secret scalar.
func NewStaticKey(secret []byte) (StaticKey, error) {
	if len(secret) != 32 {
		return StaticKey{}, fmt.Errorf("static key secret has %d bytes, want 32", len(secret))
	}
	priv := append([]byte(nil), secret...)
	pub, err := curve25519.X25519(priv, curve25519.Basepoint)
	if err != nil {
		clear(priv)
		return StaticKey{}, fmt.Errorf("derive static public key: %w", err)
	}
	return StaticKey{pair: noise.DHKey{Private: priv, Public: pub}}, nil
}

// Public returns a defensive copy of the 32-byte public key.
func (k StaticKey) Public() []byte {
	if len(k.pair.Public) != 32 {
		return nil
	}
	return append([]byte(nil), k.pair.Public...)
}

// Private returns a defensive copy of the 32-byte private key for persistence
// inside a root/SYSTEM-only trust store. Callers must clear() the returned slice.
func (k StaticKey) Private() []byte {
	if len(k.pair.Private) != 32 {
		return nil
	}
	return append([]byte(nil), k.pair.Private...)
}

// PublicBase64 returns the standard base64 representation of the 32-byte public key.
func (k StaticKey) PublicBase64() string {
	if len(k.pair.Public) != 32 {
		return ""
	}
	return base64.StdEncoding.EncodeToString(k.pair.Public)
}

// Fingerprint returns the first 8 lowercase hex characters of SHA-256(public_key).
func (k StaticKey) Fingerprint() string {
	return PublicKeyFingerprint(k.pair.Public)
}

// Zero wipes the private key bytes in memory.
func (k *StaticKey) Zero() {
	if k == nil {
		return
	}
	clear(k.pair.Private)
	k.pair.Private = nil
}

// PublicKeyFingerprint computes the 8-char lowercase hex trust anchor fingerprint
// of a raw 32-byte X25519 public key.
func PublicKeyFingerprint(pub []byte) string {
	if len(pub) != 32 {
		return ""
	}
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:4])
}

// ParsePublicKeyBase64 decodes a 32-byte X25519 public key from standard or raw base64.
func ParsePublicKeyBase64(encoded string) ([]byte, error) {
	trimmed := strings.TrimSpace(encoded)
	if trimmed == "" {
		return nil, errors.New("public key is empty")
	}
	raw, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(trimmed)
		if err != nil {
			raw, err = base64.RawURLEncoding.DecodeString(trimmed)
			if err != nil {
				return nil, fmt.Errorf("decode public key: %w", err)
			}
		}
	}
	if len(raw) != 32 {
		return nil, fmt.Errorf("public key has %d bytes, want 32", len(raw))
	}
	return raw, nil
}

// Prologue computes the bit-exact Noise_IK handshake prologue:
//
//	utf8("linger-priv-helper/1") || raw_32bytes(helper_static_pubkey) || utf8(computer_id) || 0x00 || utf8(room_id)
func Prologue(helperStaticPub []byte, computerID, roomID string) ([]byte, error) {
	if len(helperStaticPub) != 32 {
		return nil, fmt.Errorf("helper static public key has %d bytes, want 32", len(helperStaticPub))
	}
	if computerID == "" || strings.ContainsRune(computerID, '\x00') {
		return nil, errors.New("computer_id must be non-empty and contain no NUL bytes")
	}
	if roomID == "" || strings.ContainsRune(roomID, '\x00') {
		return nil, errors.New("room_id must be non-empty and contain no NUL bytes")
	}
	out := make([]byte, 0, len(ProtocolProloguePrefix)+32+len(computerID)+1+len(roomID))
	out = append(out, ProtocolProloguePrefix...)
	out = append(out, helperStaticPub...)
	out = append(out, computerID...)
	out = append(out, 0x00)
	out = append(out, roomID...)
	return out, nil
}
