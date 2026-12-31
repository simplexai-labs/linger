//go:build windows

package ipc

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows/registry"
)

// PipeNameForMachineGUID derives the deterministic Windows Named Pipe path for
// this machine from HKLM\SOFTWARE\Microsoft\Cryptography\MachineGuid.
func PipeNameForMachineGUID(guid string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(guid))))
	return `\\.\pipe\LingerPrivilegedHelper-` + hex.EncodeToString(sum[:8])
}

// DefaultEndpoint returns the deterministic per-machine Windows Named Pipe path.
func DefaultEndpoint() string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer key.Close()
	guid, _, err := key.GetStringValue("MachineGuid")
	if err != nil || strings.TrimSpace(guid) == "" {
		return ""
	}
	return PipeNameForMachineGUID(guid)
}

func dialEndpoint(ctx context.Context, addr string) (net.Conn, error) {
	if addr == "" {
		return nil, ErrHelperNotInstalled
	}
	dialCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := winio.DialPipeContext(dialCtx, addr)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) {
			return nil, ErrHelperNotInstalled
		}
		return nil, err
	}
	return conn, nil
}
