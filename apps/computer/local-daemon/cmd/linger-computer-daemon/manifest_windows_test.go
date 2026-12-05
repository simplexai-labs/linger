//go:build windows

package main

import (
	"syscall"
	"testing"
	"unsafe"
)

type actCtxW struct {
	cbSize                 uint32
	dwFlags                uint32
	lpSource               *uint16
	wProcessorArchitecture uint16
	wLangID                uint16
	lpAssemblyDirectory    *uint16
	lpResourceName         uintptr
	lpApplicationName      *uint16
	hModule                uintptr
}

const actCtxFlagResourceNameValid = 0x00000008

func verifyWindowsActCtxLongPathAware(t *testing.T, exePath string) {
	t.Helper()

	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	createActCtxW := kernel32.NewProc("CreateActCtxW")
	releaseActCtx := kernel32.NewProc("ReleaseActCtx")
	queryActCtxSettingsW := kernel32.NewProc("QueryActCtxSettingsW")

	sourcePtr, err := syscall.UTF16PtrFromString(exePath)
	if err != nil {
		t.Fatalf("encode exePath %q: %v", exePath, err)
	}
	ctx := actCtxW{
		cbSize:         uint32(unsafe.Sizeof(actCtxW{})),
		dwFlags:        actCtxFlagResourceNameValid,
		lpSource:       sourcePtr,
		lpResourceName: createProcessManID,
	}
	handle, _, callErr := createActCtxW.Call(uintptr(unsafe.Pointer(&ctx)))
	if handle == 0 || handle == ^uintptr(0) {
		t.Fatalf("CreateActCtxW(%s) failed: %v", exePath, callErr)
	}
	defer func() {
		_, _, _ = releaseActCtx.Call(handle)
	}()

	nsPtr, err := syscall.UTF16PtrFromString(winSettings2016NS)
	if err != nil {
		t.Fatalf("encode namespace: %v", err)
	}
	namePtr, err := syscall.UTF16PtrFromString("longPathAware")
	if err != nil {
		t.Fatalf("encode setting name: %v", err)
	}
	var buf [64]uint16
	var written uintptr
	ok, _, callErr := queryActCtxSettingsW.Call(
		0,
		handle,
		uintptr(unsafe.Pointer(nsPtr)),
		uintptr(unsafe.Pointer(namePtr)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		uintptr(unsafe.Pointer(&written)),
	)
	if ok == 0 {
		t.Fatalf("QueryActCtxSettingsW(longPathAware) on %s failed: %v", exePath, callErr)
	}
	if got := syscall.UTF16ToString(buf[:]); got != "true" {
		t.Fatalf("QueryActCtxSettingsW(longPathAware) on %s = %q, want %q", exePath, got, "true")
	}
}
