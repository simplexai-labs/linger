//go:build !darwin

package main

import (
	"errors"
	"net"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/daemon"
)

func newDarwinDeveloperIDVerifier(string, string, int) daemon.PeerVerifier {
	return &daemon.StaticPeerVerifier{
		ModeName: "none",
		Check: func(net.Conn) (daemon.PeerIdentity, error) {
			return daemon.PeerIdentity{}, errors.New("darwin verifier unavailable on this OS")
		},
	}
}

func newNonRootSameUIDVerifier(int) daemon.PeerVerifier {
	return &daemon.StaticPeerVerifier{
		ModeName: "none",
		Check: func(net.Conn) (daemon.PeerIdentity, error) {
			return daemon.PeerIdentity{}, errors.New("nonroot_test_uid verifier is only available on darwin")
		},
	}
}

type stubNonDarwinProbe struct{}

func (stubNonDarwinProbe) IsScreenSharingReachable(string) bool { return false }
func (stubNonDarwinProbe) IsScreenLocked() bool                 { return false }
func (stubNonDarwinProbe) HasProtectedSystemPrompt() bool       { return false }
func (stubNonDarwinProbe) LocalHIDIdleSeconds() float64         { return 60 }

func buildPlatformBackend(rfbAddr, accountHint string, requireRFBAuth bool) daemon.Backend {
	return &daemon.MacOSScreenSharingBackend{
		RFBAddr:        rfbAddr,
		AccountHint:    accountHint,
		Probe:          stubNonDarwinProbe{},
		RequireRFBAuth: requireRFBAuth,
	}
}
