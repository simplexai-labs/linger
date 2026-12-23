//go:build !unix && !windows

package app

import (
	"context"
	"errors"
	"net"
)

func privateTakeoverSocket(string) bool { return false }

func dialTakeoverBridge(context.Context, string) (net.Conn, error) {
	return nil, errors.New("browser takeover bridge is unsupported on this platform")
}
