//go:build darwin && !cgo

package daemon

import (
	"errors"
	"net"
	"time"
)

// DarwinDeveloperIDVerifier fails closed when compiled without CGo because
// Security.framework audit-token code-signature verification requires CGo.
type DarwinDeveloperIDVerifier struct {
	TeamID            string
	AllowedBundleID   string
	AuthorizedUID     int
	RequireHardenedRT bool
}

func (v *DarwinDeveloperIDVerifier) Mode() string { return "developer_id" }

func (v *DarwinDeveloperIDVerifier) Verify(net.Conn) (PeerIdentity, error) {
	return PeerIdentity{}, errors.New("macOS Developer ID verification requires CGO_ENABLED=1")
}

// NonRootSameUIDVerifier fails closed without CGo.
type NonRootSameUIDVerifier struct {
	ExpectedUID int
}

func (v *NonRootSameUIDVerifier) Mode() string { return "developer_id" }

func (v *NonRootSameUIDVerifier) Verify(net.Conn) (PeerIdentity, error) {
	return PeerIdentity{}, errors.New("macOS LOCAL_PEERTOKEN verification requires CGO_ENABLED=1")
}

// LiveMacOSHostProbe provides a minimal fallback probe when compiled without CGo.
type LiveMacOSHostProbe struct{}

func (LiveMacOSHostProbe) IsScreenSharingReachable(addr string) bool {
	if ValidateLoopbackRFBAddr(addr) != nil {
		return false
	}
	conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (LiveMacOSHostProbe) IsScreenLocked() bool           { return false }
func (LiveMacOSHostProbe) HasProtectedSystemPrompt() bool { return false }
func (LiveMacOSHostProbe) LocalHIDIdleSeconds() float64   { return 60 }
