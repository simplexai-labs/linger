//go:build windows

package mobilegateway

import "net"

// windowsTCPWriteBufferBytes caps the kernel TCP send buffer on Windows, where
// TCP_NOTSENT_LOWAT is unavailable. This shrinks kernel queuing behind bulk
// downloads (complementing, rather than replacing, negotiated downlink_window
// flow control for frames already handed to WriteMessage).
const windowsTCPWriteBufferBytes = 256 * 1024

func configureTCPSendBuffer(conn *net.TCPConn) error {
	return conn.SetWriteBuffer(windowsTCPWriteBufferBytes)
}
