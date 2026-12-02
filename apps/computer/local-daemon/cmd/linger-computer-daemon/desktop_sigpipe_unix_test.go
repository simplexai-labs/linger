//go:build unix

package main

import (
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
)

func TestDesktopSIGPIPEChildPreservesDefaultHelper(t *testing.T) {
	if os.Getenv("LINGER_TEST_SIGPIPE_CHILD") != "1" {
		return
	}
	if signal.Ignored(syscall.SIGPIPE) {
		os.Exit(11)
	}
	os.Exit(0)
}

func TestAbsorbDesktopSIGPIPEKeepsChildDefaultDisposition(t *testing.T) {
	stopSIGPIPE := absorbDesktopSIGPIPE()
	defer stopSIGPIPE()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestDesktopSIGPIPEChildPreservesDefaultHelper$")
	cmd.Env = append(os.Environ(), "LINGER_TEST_SIGPIPE_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child inherited ignored SIGPIPE or failed: %v (output=%q)", err, string(out))
	}
}
