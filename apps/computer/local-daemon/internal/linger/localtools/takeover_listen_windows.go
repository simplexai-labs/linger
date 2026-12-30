//go:build windows

package localtools

import (
	"errors"
	"net"

	"github.com/Microsoft/go-winio"
	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

func listenTakeoverBridge(path string) (net.Listener, error) {
	if !validWindowsTakeoverPipeName(path) {
		return nil, errors.New("invalid private browser takeover configuration")
	}
	descriptor, err := privatefs.PipeSecurityDescriptor()
	if err != nil {
		return nil, err
	}
	return winio.ListenPipe(path, &winio.PipeConfig{
		SecurityDescriptor: descriptor,
		InputBufferSize:    65536,
		OutputBufferSize:   65536,
	})
}
