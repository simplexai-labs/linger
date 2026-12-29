//go:build windows

package app

import (
	"context"
	"errors"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func privateTakeoverSocket(socket string) bool {
	return validWindowsTakeoverPipeName(socket)
}

func dialTakeoverBridge(ctx context.Context, socket string) (net.Conn, error) {
	if !privateTakeoverSocket(socket) {
		return nil, errors.New("invalid private browser takeover pipe")
	}
	conn, err := winio.DialPipeContext(ctx, socket)
	if err != nil {
		return nil, err
	}
	if err := verifyTakeoverPipeServerOwner(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func verifyTakeoverPipeServerOwner(conn net.Conn) error {
	file, ok := conn.(interface{ Fd() uintptr })
	if !ok {
		return errors.New("takeover pipe handle is unavailable")
	}
	var serverPID uint32
	if err := windows.GetNamedPipeServerProcessId(windows.Handle(file.Fd()), &serverPID); err != nil {
		return err
	}
	if serverPID == 0 {
		return errors.New("takeover pipe server pid is unavailable")
	}
	proc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, serverPID)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(proc)

	var serverTok windows.Token
	if err := windows.OpenProcessToken(proc, windows.TOKEN_QUERY, &serverTok); err != nil {
		return err
	}
	defer serverTok.Close()

	serverUser, err := serverTok.GetTokenUser()
	if err != nil || serverUser == nil || serverUser.User.Sid == nil {
		return errors.New("takeover pipe server user is unavailable")
	}
	currentUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || currentUser == nil || currentUser.User.Sid == nil {
		return errors.New("current user sid is unavailable")
	}
	if !serverUser.User.Sid.Equals(currentUser.User.Sid) {
		return errors.New("takeover pipe server belongs to a different user")
	}
	return nil
}
