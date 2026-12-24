//go:build darwin || linux

package mobilegateway

import (
	"net"

	"golang.org/x/sys/unix"
)

func configureTCPSendBuffer(conn *net.TCPConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var setErr error
	if err := raw.Control(func(fd uintptr) {
		setErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_NOTSENT_LOWAT, tcpNotSentLowatBytes)
	}); err != nil {
		return err
	}
	return setErr
}
