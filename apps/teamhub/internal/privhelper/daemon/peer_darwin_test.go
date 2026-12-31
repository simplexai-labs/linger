//go:build darwin && cgo

package daemon

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestDarwinLocalPeerTokenVerifiesRealUnixSocketCaller(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "lgr-peer-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)

	sockPath := filepath.Join(sockDir, "p.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	verifier := &NonRootSameUIDVerifier{ExpectedUID: os.Geteuid()}
	errCh := make(chan error, 1)
	peerCh := make(chan PeerIdentity, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			errCh <- err
			return
		}
		defer conn.Close()
		peer, err := verifier.Verify(conn)
		peerCh <- peer
		errCh <- err
	}()

	clientConn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer clientConn.Close()

	if err := <-errCh; err != nil {
		t.Fatalf("LOCAL_PEERTOKEN verification failed on real macOS socket: %v", err)
	}
	peer := <-peerCh
	if peer.PID != os.Getpid() || peer.UID != os.Geteuid() || peer.Path == "" {
		t.Fatalf("unexpected verified peer identity: %+v (want pid=%d uid=%d)", peer, os.Getpid(), os.Geteuid())
	}
}
