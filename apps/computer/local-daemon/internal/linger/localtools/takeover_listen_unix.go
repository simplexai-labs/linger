//go:build unix

package localtools

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

func listenTakeoverBridge(path string) (net.Listener, error) {
	if (runtime.GOOS != "darwin" && runtime.GOOS != "linux") || !filepath.IsAbs(path) || privatefs.CheckPath(filepath.Dir(path), "directory", true) != nil {
		return nil, errors.New("invalid private browser takeover configuration")
	}
	if entry, err := os.Lstat(path); err == nil {
		if entry.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("invalid private browser takeover socket path")
		}
		conn, dialErr := net.DialTimeout("unix", path, time.Second)
		if dialErr == nil {
			_ = conn.Close()
			return nil, errors.New("browser takeover already running")
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return nil, dialErr
		}
		if err = os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}
