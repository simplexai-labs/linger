package localtools

import "errors"

type windowsWindowOwnerToken struct {
	ownerPID         uint32
	ownerCreateTime  uint64
	hostedPID        uint32
	hostedCreateTime uint64
}

func verifyWindowsWindowOwner(
	hwnd uintptr,
	expectedPID int,
	windowExists bool,
	ownerPID uint32,
	inspect func(pid, windowID int64) windowsWindowIdentity,
	createTime func(pid uint32) (uint64, bool),
) (windowsWindowOwnerToken, error) {
	if hwnd == 0 || expectedPID <= 0 {
		return windowsWindowOwnerToken{}, errors.New("window capture requires a valid handle and process id")
	}
	if !windowExists {
		return windowsWindowOwnerToken{}, errors.New("target window no longer exists")
	}
	if ownerPID == 0 {
		return windowsWindowOwnerToken{}, errors.New("target window process id is unavailable")
	}
	if createTime == nil {
		return windowsWindowOwnerToken{}, errors.New("target window process creation time verifier unavailable")
	}
	ownerCreated, ok := createTime(ownerPID)
	if !ok {
		return windowsWindowOwnerToken{}, errors.New("target window process creation time is unavailable")
	}
	token := windowsWindowOwnerToken{
		ownerPID:        ownerPID,
		ownerCreateTime: ownerCreated,
	}
	if int(ownerPID) != expectedPID {
		// UWP applications run under ApplicationFrameHost.exe while CUA may
		// record the hosted CoreWindow PID. Bind both the frame host and
		// hosted process PIDs and creation times fail-closed.
		if inspect == nil {
			return windowsWindowOwnerToken{}, errors.New("target window belongs to a different process")
		}
		id := inspect(int64(expectedPID), int64(hwnd))
		if !id.Exists || id.PID != int64(ownerPID) || id.HostedPID != int64(expectedPID) || id.HostedPID <= 0 {
			return windowsWindowOwnerToken{}, errors.New("target window belongs to a different process")
		}
		hostedPID := uint32(id.HostedPID)
		hostedCreated, ok := createTime(hostedPID)
		if !ok {
			return windowsWindowOwnerToken{}, errors.New("target hosted window process creation time is unavailable")
		}
		token.hostedPID = hostedPID
		token.hostedCreateTime = hostedCreated
	}
	return token, nil
}
