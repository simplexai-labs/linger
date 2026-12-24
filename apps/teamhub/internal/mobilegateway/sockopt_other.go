//go:build !darwin && !linux && !windows

package mobilegateway

import "net"

func configureTCPSendBuffer(*net.TCPConn) error {
	return nil
}
