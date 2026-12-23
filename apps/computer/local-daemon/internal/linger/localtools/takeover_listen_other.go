//go:build !unix && !windows

package localtools

import (
	"errors"
	"net"
)

func listenTakeoverBridge(string) (net.Listener, error) {
	return nil, errors.New("invalid private browser takeover configuration")
}
