package daemon

import (
	"errors"
	"net"
)

// StaticPeerVerifier is a test helper PeerVerifier accepting or rejecting
// connections via an injected callback. Production binaries always construct
// DarwinDeveloperIDVerifier (macOS) or WindowsCallerVerifier (Windows).
type StaticPeerVerifier struct {
	ModeName string
	Check    func(conn net.Conn) (PeerIdentity, error)
}

// Mode returns ModeName (defaulting to "none").
func (v *StaticPeerVerifier) Mode() string {
	if v == nil || v.ModeName == "" {
		return "none"
	}
	return v.ModeName
}

// Verify invokes v.Check or fails closed if unset.
func (v *StaticPeerVerifier) Verify(conn net.Conn) (PeerIdentity, error) {
	if v == nil || v.Check == nil {
		return PeerIdentity{}, errors.New("peer verifier unconfigured")
	}
	return v.Check(conn)
}
