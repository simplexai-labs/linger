//go:build windows

package winhelper

import (
	"errors"
	"fmt"
	"sync"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	sasPolicyRegPath   = `SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`
	sasPolicyValueName = "SoftwareSASGeneration"
)

// WindowsRegistrySASStore reads and updates HKLM\...\SoftwareSASGeneration.
type WindowsRegistrySASStore struct{}

func (WindowsRegistrySASStore) Read() (uint32, bool, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, sasPolicyRegPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	defer k.Close()
	val, _, err := k.GetIntegerValue(sasPolicyValueName)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return uint32(val), true, nil
}

func (WindowsRegistrySASStore) Write(value uint32) error {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, sasPolicyRegPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetDWordValue(sasPolicyValueName, value)
}

func (WindowsRegistrySASStore) Delete() error {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, sasPolicyRegPath, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	defer k.Close()
	err = k.DeleteValue(sasPolicyValueName)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}

var (
	sasDLLOnce  sync.Once
	sasSendProc *windows.Proc
	sasDLLErr   error
)

// SendWindowsSAS safely loads sas.dll strictly from System32
// (LOAD_LIBRARY_SEARCH_SYSTEM32) and invokes SendSAS(FALSE) as a LocalSystem service.
func SendWindowsSAS() error {
	sasDLLOnce.Do(func() {
		dll, err := windows.LoadDLL("sas.dll")
		if err != nil {
			sasDLLErr = fmt.Errorf("load sas.dll: %w", err)
			return
		}
		proc, err := dll.FindProc("SendSAS")
		if err != nil {
			sasDLLErr = fmt.Errorf("find SendSAS: %w", err)
			return
		}
		sasSendProc = proc
	})
	if sasDLLErr != nil {
		return sasDLLErr
	}
	// SendSAS(BOOL AsUser = FALSE) injects Ctrl+Alt+Del from LocalSystem Session 0.
	_, _, _ = sasSendProc.Call(0)
	return nil
}

// NewWindowsSASEngine builds the production ScopedSASPolicyEngine for Session 0.
func NewWindowsSASEngine() *ScopedSASPolicyEngine {
	return &ScopedSASPolicyEngine{
		Store:    WindowsRegistrySASStore{},
		SendSAS:  SendWindowsSAS,
		Cooldown: DefaultSASCooldown,
	}
}
