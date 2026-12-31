//go:build windows

package winhelper

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/privhelper/proto"
)

var (
	modUser32                     = windows.NewLazySystemDLL("user32.dll")
	procOpenInputDesktop          = modUser32.NewProc("OpenInputDesktop")
	procSetThreadDesktop          = modUser32.NewProc("SetThreadDesktop")
	procCloseDesktop              = modUser32.NewProc("CloseDesktop")
	procGetUserObjectInformationW = modUser32.NewProc("GetUserObjectInformationW")
	procGetSystemMetrics          = modUser32.NewProc("GetSystemMetrics")
	procGetDC                     = modUser32.NewProc("GetDC")
	procReleaseDC                 = modUser32.NewProc("ReleaseDC")
	procSendInput                 = modUser32.NewProc("SendInput")
	procGetLastInputInfo          = modUser32.NewProc("GetLastInputInfo")
	procGetTickCount64            = modKernel32.NewProc("GetTickCount64")
	procSetProcessDpiAwarenessCtx = modUser32.NewProc("SetProcessDpiAwarenessContext")

	modGdi32                   = windows.NewLazySystemDLL("gdi32.dll")
	procCreateCompatibleDC     = modGdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = modGdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = modGdi32.NewProc("SelectObject")
	procBitBlt                 = modGdi32.NewProc("BitBlt")
	procGetDIBits              = modGdi32.NewProc("GetDIBits")
	procDeleteObject           = modGdi32.NewProc("DeleteObject")
	procDeleteDC               = modGdi32.NewProc("DeleteDC")
)

const (
	desktopAccessAll      = 0x0001 | 0x0002 | 0x0040 | 0x0080 | 0x0100 | 0x000F0000
	uoiName               = 2
	smXVirtualScreen      = 76
	smYVirtualScreen      = 77
	smCXVirtualScreen     = 78
	smCYVirtualScreen     = 79
	srccopyCaptureBlt     = 0x00CC0020 | 0x40000000
	dibRGBColors          = 0
	biRGB                 = 0
	inputMouse            = 0
	inputKeyboard         = 1
	mouseEventfMove       = 0x0001
	mouseEventfLeftDown   = 0x0002
	mouseEventfLeftUp     = 0x0004
	mouseEventfRightDown  = 0x0008
	mouseEventfRightUp    = 0x0010
	mouseEventfWheel      = 0x0800
	mouseEventfHWheel     = 0x01000
	mouseEventfVirtualDsk = 0x4000
	mouseEventfAbsolute   = 0x8000
	keyEventfKeyUp        = 0x0002
	keyEventfUnicode      = 0x0004
)

type bitmapInfoHeader struct {
	biSize          uint32
	biWidth         int32
	biHeight        int32
	biPlanes        uint16
	biBitCount      uint16
	biCompression   uint32
	biSizeImage     uint32
	biXPelsPerMeter int32
	biYPelsPerMeter int32
	biClrUsed       uint32
	biClrImportant  uint32
}

type lastInputInfo struct {
	cbSize uint32
	dwTime uint32
}

type mouseInput struct {
	dx          int32
	dy          int32
	mouseData   uint32
	dwFlags     uint32
	time        uint32
	dwExtraInfo uintptr
}

type keybdInput struct {
	wVk         uint16
	wScan       uint16
	dwFlags     uint32
	time        uint32
	dwExtraInfo uintptr
}

type winInput struct {
	kind uint32
	_    uint32
	data [32]byte // covers largest union member on amd64/arm64 (40 bytes total)
}

type inputCommand struct {
	kind    byte
	payload []byte
}

// RunDesktopWorker connects to Session 0's SYSTEM-only Named Pipe and runs two
// dedicated windowless OS threads (CaptureThread and InputThread) that hot-switch
// WinSta0\Default <-> WinSta0\Winlogon via OpenInputDesktop + SetThreadDesktop.
func RunDesktopWorker(ctx context.Context, pipeName string) error {
	// Per-Monitor v2 DPI awareness so virtual screen bounds and SendInput align 1:1.
	_, _, _ = procSetProcessDpiAwarenessCtx.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)

	conn, err := winio.DialPipeContext(ctx, pipeName)
	if err != nil {
		return err
	}
	defer conn.Close()

	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		writeMu         sync.Mutex
		desktopPaused   atomic.Bool
		lastRemoteInput atomic.Int64
		inputCh         = make(chan inputCommand, 64)
		wg              sync.WaitGroup
	)

	sendPacket := func(kind byte, payload []byte) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return WriteWorkerPacket(conn, kind, payload)
	}

	// Dedicated windowless CaptureThread.
	wg.Add(1)
	go func() {
		defer wg.Done()
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		var (
			boundName string
			frameID   uint32
			ticker    = time.NewTicker(100 * time.Millisecond)
		)
		defer ticker.Stop()

		for {
			select {
			case <-workCtx.Done():
				return
			case <-ticker.C:
				deskName := bindThreadToInputDesktop(boundName)
				if deskName != "" && deskName != boundName {
					boundName = deskName
					evRaw, _ := json.Marshal(proto.SessionStateEvent{
						State:          "active",
						DesktopContext: mapWindowsDesktopContext(deskName),
					})
					_ = sendPacket(WorkerMsgState, evRaw)
				}

				// Physical local input Anti-Hijack (ignore our own recent SendInput calls).
				if isLocalPhysicalInputActive(lastRemoteInput.Load()) {
					if !desktopPaused.Swap(true) {
						evRaw, _ := json.Marshal(proto.SessionStateEvent{
							State:          "desktop_user_active",
							DesktopContext: mapWindowsDesktopContext(boundName),
						})
						_ = sendPacket(WorkerMsgState, evRaw)
					}
				} else if desktopPaused.Swap(false) {
					evRaw, _ := json.Marshal(proto.SessionStateEvent{
						State:          "active",
						DesktopContext: mapWindowsDesktopContext(boundName),
					})
					_ = sendPacket(WorkerMsgState, evRaw)
				}

				jpegBytes, w, h, ok := captureVirtualDesktopJPEG()
				if !ok {
					continue
				}
				frameID++
				hdr := proto.VideoFrameChunkHeader{
					FrameID:   frameID,
					LogicalW:  uint16(min(w, 0xFFFF)),
					LogicalH:  uint16(min(h, 0xFFFF)),
					ScaleX100: 100,
					Codec:     proto.VideoCodecJPEG,
					Context:   proto.ParseDesktopContextCode(mapWindowsDesktopContext(boundName)),
					Flags:     proto.VideoFlagCursorVisible,
				}
				if err := sendPacket(WorkerMsgFrame, EncodeWorkerFrame(hdr, jpegBytes)); err != nil {
					cancel()
					return
				}
			}
		}
	}()

	// Dedicated windowless InputThread.
	wg.Add(1)
	go func() {
		defer wg.Done()
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		var boundName string
		for {
			select {
			case <-workCtx.Done():
				return
			case cmd := <-inputCh:
				if desktopPaused.Load() {
					clear(cmd.payload)
					continue
				}
				if next := bindThreadToInputDesktop(boundName); next != "" {
					boundName = next
				}
				lastRemoteInput.Store(time.Now().UnixMilli())
				dispatchWindowsInput(cmd)
				clear(cmd.payload)
			}
		}
	}()

	for {
		kind, payload, err := ReadWorkerPacket(conn)
		if err != nil {
			cancel()
			break
		}
		if kind == WorkerMsgClose {
			cancel()
			break
		}
		select {
		case inputCh <- inputCommand{kind: kind, payload: payload}:
		case <-workCtx.Done():
			clear(payload)
		}
	}
	wg.Wait()
	return nil
}

func bindThreadToInputDesktop(currentName string) string {
	hDesk, _, _ := procOpenInputDesktop.Call(0, 0, desktopAccessAll)
	if hDesk == 0 {
		return currentName
	}
	defer procCloseDesktop.Call(hDesk)

	name := readDesktopName(hDesk)
	if name == "" {
		return currentName
	}
	if name != currentName {
		_, _, _ = procSetThreadDesktop.Call(hDesk)
	}
	return name
}

func readDesktopName(hDesk uintptr) string {
	buf := make([]uint16, 128)
	var needed uint32
	r1, _, _ := procGetUserObjectInformationW.Call(
		hDesk,
		uoiName,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)*2),
		uintptr(unsafe.Pointer(&needed)),
	)
	if r1 == 0 {
		return ""
	}
	return windows.UTF16ToString(buf)
}

func mapWindowsDesktopContext(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "winlogon":
		return "winlogon"
	case "screen-saver":
		return "lock_screen"
	default:
		return "default"
	}
}

func isLocalPhysicalInputActive(lastRemoteMs int64) bool {
	if time.Now().UnixMilli()-lastRemoteMs < 750 {
		return false
	}
	var lii lastInputInfo
	lii.cbSize = uint32(unsafe.Sizeof(lii))
	r1, _, _ := procGetLastInputInfo.Call(uintptr(unsafe.Pointer(&lii)))
	if r1 == 0 {
		return false
	}
	tick, _, _ := procGetTickCount64.Call()
	idleMs := uint32(tick) - lii.dwTime
	return idleMs < 5000
}

func captureVirtualDesktopJPEG() ([]byte, int, int, bool) {
	vx, _, _ := procGetSystemMetrics.Call(smXVirtualScreen)
	vy, _, _ := procGetSystemMetrics.Call(smYVirtualScreen)
	vw, _, _ := procGetSystemMetrics.Call(smCXVirtualScreen)
	vh, _, _ := procGetSystemMetrics.Call(smCYVirtualScreen)
	w, h := int(int32(vw)), int(int32(vh))
	if w <= 0 || h <= 0 || w > 8192 || h > 8192 {
		return nil, 0, 0, false
	}
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, 0, 0, false
	}
	defer procReleaseDC.Call(0, screenDC)

	memDC, _, _ := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return nil, 0, 0, false
	}
	defer procDeleteDC.Call(memDC)

	hBmp, _, _ := procCreateCompatibleBitmap.Call(screenDC, uintptr(w), uintptr(h))
	if hBmp == 0 {
		return nil, 0, 0, false
	}
	defer procDeleteObject.Call(hBmp)

	oldObj, _, _ := procSelectObject.Call(memDC, hBmp)
	defer procSelectObject.Call(memDC, oldObj)

	ok, _, _ := procBitBlt.Call(memDC, 0, 0, uintptr(w), uintptr(h), screenDC, vx, vy, srccopyCaptureBlt)
	if ok == 0 {
		return nil, 0, 0, false
	}

	bih := bitmapInfoHeader{
		biSize:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		biWidth:       int32(w),
		biHeight:      -int32(h), // top-down DIB
		biPlanes:      1,
		biBitCount:    32,
		biCompression: biRGB,
	}
	pix := make([]byte, w*h*4)
	lines, _, _ := procGetDIBits.Call(
		memDC,
		hBmp,
		0,
		uintptr(h),
		uintptr(unsafe.Pointer(&pix[0])),
		uintptr(unsafe.Pointer(&bih)),
		dibRGBColors,
	)
	if lines == 0 {
		return nil, 0, 0, false
	}
	// Convert BGRA -> RGBA in place.
	for i := 0; i < len(pix); i += 4 {
		pix[i], pix[i+2] = pix[i+2], pix[i]
		pix[i+3] = 0xFF
	}
	img := &image.RGBA{Pix: pix, Stride: w * 4, Rect: image.Rect(0, 0, w, h)}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 70}); err != nil {
		return nil, 0, 0, false
	}
	return buf.Bytes(), w, h, true
}

func dispatchWindowsInput(cmd inputCommand) {
	switch cmd.kind {
	case WorkerMsgPointer:
		var ev proto.PointerEvent
		if json.Unmarshal(cmd.payload, &ev) == nil && ev.Validate() == nil {
			sendWindowsPointer(ev)
		}
	case WorkerMsgKey:
		var ev proto.KeyEvent
		if json.Unmarshal(cmd.payload, &ev) == nil && ev.Validate() == nil {
			sendWindowsKey(ev)
		}
	case WorkerMsgText:
		var ev proto.TextInput
		if json.Unmarshal(cmd.payload, &ev) == nil {
			sendWindowsText(ev.Text)
		}
	}
}

func sendWindowsPointer(ev proto.PointerEvent) {
	absX := int32(ev.X * 65535.0)
	absY := int32(ev.Y * 65535.0)
	baseFlags := uint32(mouseEventfMove | mouseEventfAbsolute | mouseEventfVirtualDsk)
	sendMouse := func(flags, data uint32) {
		var inp winInput
		inp.kind = inputMouse
		mi := mouseInput{dx: absX, dy: absY, mouseData: data, dwFlags: flags}
		copy(inp.data[:], unsafe.Slice((*byte)(unsafe.Pointer(&mi)), unsafe.Sizeof(mi)))
		_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&inp)), unsafe.Sizeof(inp))
	}
	switch ev.Action {
	case "move":
		sendMouse(baseFlags, 0)
	case "down":
		sendMouse(baseFlags|mouseEventfLeftDown, 0)
	case "up":
		sendMouse(baseFlags|mouseEventfLeftUp, 0)
	case "click":
		sendMouse(baseFlags|mouseEventfLeftDown, 0)
		sendMouse(baseFlags|mouseEventfLeftUp, 0)
	case "double_click":
		for range 2 {
			sendMouse(baseFlags|mouseEventfLeftDown, 0)
			sendMouse(baseFlags|mouseEventfLeftUp, 0)
		}
	case "right_click":
		sendMouse(baseFlags|mouseEventfRightDown, 0)
		sendMouse(baseFlags|mouseEventfRightUp, 0)
	case "scroll":
		if ev.DeltaY != 0 {
			sendMouse(baseFlags|mouseEventfWheel, uint32(int32(-ev.DeltaY)))
		}
		if ev.DeltaX != 0 {
			sendMouse(baseFlags|mouseEventfHWheel, uint32(int32(ev.DeltaX)))
		}
	}
}

func sendWindowsKey(ev proto.KeyEvent) {
	vk, ok := windowsVirtualKey(ev.Key)
	if !ok {
		return
	}
	sendVK := func(code uint16, up bool) {
		var inp winInput
		inp.kind = inputKeyboard
		flags := uint32(0)
		if up {
			flags = keyEventfKeyUp
		}
		ki := keybdInput{wVk: code, dwFlags: flags}
		copy(inp.data[:], unsafe.Slice((*byte)(unsafe.Pointer(&ki)), unsafe.Sizeof(ki)))
		_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&inp)), unsafe.Sizeof(inp))
	}
	var modVKs []uint16
	for _, m := range ev.Modifiers {
		switch m {
		case "shift":
			modVKs = append(modVKs, 0x10)
		case "ctrl":
			modVKs = append(modVKs, 0x11)
		case "alt":
			modVKs = append(modVKs, 0x12)
		case "meta":
			modVKs = append(modVKs, 0x5B)
		}
	}
	switch ev.Action {
	case "down":
		sendVK(vk, false)
	case "up":
		sendVK(vk, true)
	case "press":
		for _, m := range modVKs {
			sendVK(m, false)
		}
		sendVK(vk, false)
		sendVK(vk, true)
		for i := len(modVKs) - 1; i >= 0; i-- {
			sendVK(modVKs[i], true)
		}
	}
}

func sendWindowsText(text string) {
	units := utf16.Encode([]rune(text))
	defer clear(units)
	for _, u := range units {
		for _, flags := range []uint32{keyEventfUnicode, keyEventfUnicode | keyEventfKeyUp} {
			var inp winInput
			inp.kind = inputKeyboard
			ki := keybdInput{wScan: u, dwFlags: flags}
			copy(inp.data[:], unsafe.Slice((*byte)(unsafe.Pointer(&ki)), unsafe.Sizeof(ki)))
			_, _, _ = procSendInput.Call(1, uintptr(unsafe.Pointer(&inp)), unsafe.Sizeof(inp))
		}
	}
}

func windowsVirtualKey(key string) (uint16, bool) {
	switch key {
	case "Enter", "Return":
		return 0x0D, true
	case "Escape":
		return 0x1B, true
	case "Backspace":
		return 0x08, true
	case "Tab":
		return 0x09, true
	case "Delete":
		return 0x2E, true
	case "ArrowLeft":
		return 0x25, true
	case "ArrowUp":
		return 0x26, true
	case "ArrowRight":
		return 0x27, true
	case "ArrowDown":
		return 0x28, true
	case "Home":
		return 0x24, true
	case "End":
		return 0x23, true
	case "PageUp":
		return 0x21, true
	case "PageDown":
		return 0x22, true
	case " ":
		return 0x20, true
	}
	if len(key) == 1 {
		b := key[0]
		if b >= 'a' && b <= 'z' {
			return uint16(b - 'a' + 'A'), true
		}
		if (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') {
			return uint16(b), true
		}
	}
	return 0, false
}
