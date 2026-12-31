//go:build unix

package ipc

import (
	"context"
	"errors"
	"net"
	"os"
	"runtime"
	"syscall"
	"time"
)

// DefaultEndpoint returns the platform default local IPC address.
func DefaultEndpoint() string {
	if runtime.GOOS == "darwin" {
		return DefaultMacOSSocketPath
	}
	return ""
}

func dialEndpoint(ctx context.Context, addr string) (net.Conn, error) {
	if addr == "" {
		return nil, ErrHelperNotInstalled
	}
	if _, err := os.Stat(addr); errors.Is(err, os.ErrNotExist) {
		return nil, ErrHelperNotInstalled
	}
	var dialer net.Dialer
	dialer.Timeout = 3 * time.Second
	conn, err := dialer.DialContext(ctx, "unix", addr)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOENT) {
			return nil, ErrHelperNotInstalled
		}
		if errors.Is(err, syscall.ECONNREFUSED) {
			return nil, ErrHelperUnavailable
		}
		return nil, err
	}
	return conn, nil
}
