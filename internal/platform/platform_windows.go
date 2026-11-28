//go:build windows

package platform

import (
	"context"
	"fmt"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/topology"
)

const (
	whKeyboardLL = 13
	whMouseLL    = 14

	wmKeyDown     = 0x0100
	wmKeyUp       = 0x0101
	wmLButtonDown = 0x0201
	wmLButtonUp   = 0x0202
	wmRButtonDown = 0x0204
	wmRButtonUp   = 0x0205
	wmMButtonDown = 0x0207
	wmMButtonUp   = 0x0208
	wmMouseMove   = 0x0200
	wmMouseWheel  = 0x020A
	wmStopCapture = 0x8001

	inputMouse    = 0
	inputKeyboard = 1

	mouseEventMove     = 0x0001
	mouseEventLDown    = 0x0002
	mouseEventLUp      = 0x0004
	mouseEventRDown    = 0x0008
	mouseEventRUp      = 0x0010
	mouseEventMDown    = 0x0020
	mouseEventMUp      = 0x0040
	mouseEventWheel    = 0x0800
	mouseEventAbsolute = 0x8000

	keyEventKeyUp = 0x0002

	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procGetCursorPos        = user32.NewProc("GetCursorPos")
	procSetCursorPos        = user32.NewProc("SetCursorPos")
	procGetSystemMetrics    = user32.NewProc("GetSystemMetrics")
	procEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW     = user32.NewProc("GetMonitorInfoW")
	procSetWindowsHookExW   = user32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx = user32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx      = user32.NewProc("CallNextHookEx")
	procGetMessageW         = user32.NewProc("GetMessageW")
	procTranslateMessage    = user32.NewProc("TranslateMessage")
	procDispatchMessageW    = user32.NewProc("DispatchMessageW")
	procPostThreadMessageW  = user32.NewProc("PostThreadMessageW")
	procGetCurrentThreadId  = user32.NewProc("GetCurrentThreadId")
	procSendInput           = user32.NewProc("SendInput")
	procClipCursor          = user32.NewProc("ClipCursor")
	procOpenClipboard       = user32.NewProc("OpenClipboard")
	procCloseClipboard      = user32.NewProc("CloseClipboard")
	procEmptyClipboard      = user32.NewProc("EmptyClipboard")
	procSetClipboardData    = user32.NewProc("SetClipboardData")
	procGetClipboardData    = user32.NewProc("GetClipboardData")
	procGlobalAlloc         = kernel32.NewProc("GlobalAlloc")
	procGlobalLock          = kernel32.NewProc("GlobalLock")
	procGlobalUnlock        = kernel32.NewProc("GlobalUnlock")
	procGlobalFree          = kernel32.NewProc("GlobalFree")
	procGlobalSize          = kernel32.NewProc("GlobalSize")
)

type winPoint struct {
	X int32
	Y int32
}

type winRect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type winMonitorInfo struct {
	Size     uint32
	Monitor  winRect
	WorkArea winRect
	Flags    uint32
}

type winMSG struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	PT      winPoint
	Private uint32
}

type winMouseInput struct {
	DX        int32
	DY        int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type winKeybdInput struct {
	Vk        uint16
	Scan      uint16
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type winInputUnion struct {
	Mouse winMouseInput
}

type winInput struct {
	Type uint32
	Data winInputUnion
}

type winMSLLHookStruct struct {
	PT        winPoint
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type winKBDLLHookStruct struct {
	Vk        uint32
	ScanCode  uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

type windowsPlatform struct {
	mu            sync.Mutex
	out           chan<- event.InputEvent
	held          map[string]bool
	hookThreadID  uint32
	mouseHook     uintptr
	keyHook       uintptr
	mouseCallback uintptr
	keyCallback   uintptr
	stopOnce      sync.Once
	closeOnce     sync.Once
}

func newWindowsPlatform() (Platform, error) {
	p := &windowsPlatform{held: make(map[string]bool)}
	return NewFiltered(p), nil
}

func (p *windowsPlatform) Name() string { return "windows" }

func (p *windowsPlatform) ScreenLayout() (topology.Layout, error) {
	var monitors []topology.Monitor
	callback := syscall.NewCallback(func(handle uintptr, _ uintptr, _ uintptr, _ uintptr) uintptr {
		info := winMonitorInfo{Size: uint32(unsafe.Sizeof(winMonitorInfo{}))}
		ret, _, _ := procGetMonitorInfoW.Call(handle, uintptr(unsafe.Pointer(&info)))
		if ret == 0 {
			return 1
		}
		monitors = append(monitors, topology.Monitor{
			ID:     fmt.Sprintf("display-%d", len(monitors)+1),
			X:      int(info.Monitor.Left),
			Y:      int(info.Monitor.Top),
			Width:  int(info.Monitor.Right - info.Monitor.Left),
			Height: int(info.Monitor.Bottom - info.Monitor.Top),
			Scale:  1,
		})
		return 1
	})
	ret, _, callErr := procEnumDisplayMonitors.Call(0, 0, callback, 0)
	if ret == 0 && callErr != nil && callErr != syscall.Errno(0) {
		return topology.Layout{}, fmt.Errorf("enumerate displays: %w", callErr)
	}
	if len(monitors) == 0 {
		width, _, _ := procGetSystemMetrics.Call(0)
		height, _, _ := procGetSystemMetrics.Call(1)
		monitors = append(monitors, topology.Monitor{ID: "display-1", Width: int(width), Height: int(height), Scale: 1})
	}
	return topology.Layout{Version: 1, Monitors: monitors}, nil
}

func (p *windowsPlatform) CursorPosition() (topology.Point, error) {
	var point winPoint
	ret, _, err := procGetCursorPos.Call(uintptr(unsafe.Pointer(&point)))
	if ret == 0 {
		return topology.Point{}, err
	}
	return topology.Point{X: float64(point.X), Y: float64(point.Y)}, nil
}

func (p *windowsPlatform) SetCursor(position topology.Point) error {
	ret, _, err := procSetCursorPos.Call(uintptr(int32(position.X)), uintptr(int32(position.Y)))
	if ret == 0 {
		return err
	}
	return nil
}

func (p *windowsPlatform) StartCapture(ctx context.Context, out chan<- event.InputEvent) error {
	ready := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		p.mu.Lock()
		p.out = out
		p.hookThreadID = uint32(currentThreadID())
		p.mu.Unlock()
		p.mouseCallback = syscall.NewCallback(p.mouseHookProc)
		p.keyCallback = syscall.NewCallback(p.keyboardHookProc)
		mouseHook, _, err := procSetWindowsHookExW.Call(whMouseLL, p.mouseCallback, 0, 0)
		if mouseHook == 0 {
			ready <- fmt.Errorf("install mouse hook: %v", err)
			close(done)
			return
		}
		keyHook, _, err := procSetWindowsHookExW.Call(whKeyboardLL, p.keyCallback, 0, 0)
		if keyHook == 0 {
			_, _, _ = procUnhookWindowsHookEx.Call(mouseHook)
			ready <- fmt.Errorf("install keyboard hook: %v", err)
			close(done)
			return
		}
		p.mu.Lock()
		p.mouseHook, p.keyHook = mouseHook, keyHook
		p.mu.Unlock()
		ready <- nil
		var msg winMSG
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if ret == 0 || ret == ^uintptr(0) || msg.Message == wmStopCapture {
				break
			}
			_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
			_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
		}
		_, _, _ = procUnhookWindowsHookEx.Call(mouseHook)
		_, _, _ = procUnhookWindowsHookEx.Call(keyHook)
		close(done)
	}()
	if err := <-ready; err != nil {
		return err
	}
	go func() {
		select {
		case <-ctx.Done():
			_ = p.StopCapture()
		case <-done:
		}
	}()
	return nil
}

func (p *windowsPlatform) StopCapture() error {
	p.stopOnce.Do(func() {
		p.mu.Lock()
		threadID := p.hookThreadID
		p.out = nil
		p.mu.Unlock()
		if threadID != 0 {
			_, _, _ = procPostThreadMessageW.Call(uintptr(threadID), wmStopCapture, 0, 0)
		}
	})
	return nil
}

func currentThreadID() uint32 {
	id, _, _ := procGetCurrentThreadId.Call()
	return uint32(id)
}

func (p *windowsPlatform) mouseHookProc(code int32, wParam uintptr, lParam uintptr) uintptr {
	p.mu.Lock()
	hook := p.mouseHook
	out := p.out
	p.mu.Unlock()
	if code >= 0 && out != nil {
		data := (*winMSLLHookStruct)(unsafe.Pointer(lParam))
		now := inputTimestamp()
		switch wParam {
		case wmMouseMove:
			p.emit(out, event.InputEvent{Kind: event.MoveAbsolute, X: float64(data.PT.X), Y: float64(data.PT.Y), Timestamp: now})
		case wmLButtonDown:
			p.emit(out, event.InputEvent{Kind: event.Button, Button: "left", Pressed: true, Timestamp: now})
		case wmLButtonUp:
			p.emit(out, event.InputEvent{Kind: event.Button, Button: "left", Pressed: false, Timestamp: now})
		case wmRButtonDown:
			p.emit(out, event.InputEvent{Kind: event.Button, Button: "right", Pressed: true, Timestamp: now})
		case wmRButtonUp:
			p.emit(out, event.InputEvent{Kind: event.Button, Button: "right", Pressed: false, Timestamp: now})
		case wmMButtonDown:
			p.emit(out, event.InputEvent{Kind: event.Button, Button: "middle", Pressed: true, Timestamp: now})
		case wmMButtonUp:
			p.emit(out, event.InputEvent{Kind: event.Button, Button: "middle", Pressed: false, Timestamp: now})
		case wmMouseWheel:
			delta := int16(data.MouseData >> 16)
			p.emit(out, event.InputEvent{Kind: event.Scroll, DY: float64(delta) / 120, Timestamp: now})
		}
	}
	ret, _, _ := procCallNextHookEx.Call(hook, uintptr(code), wParam, lParam)
	return ret
}

func (p *windowsPlatform) keyboardHookProc(code int32, wParam uintptr, lParam uintptr) uintptr {
	p.mu.Lock()
	hook := p.keyHook
	out := p.out
	p.mu.Unlock()
	if code >= 0 && out != nil {
		data := (*winKBDLLHookStruct)(unsafe.Pointer(lParam))
		if key, ok := keyName(uint16(data.Vk)); ok {
			p.emit(out, event.InputEvent{Kind: event.Key, Key: key, Pressed: wParam == wmKeyDown, Timestamp: inputTimestamp()})
		}
	}
	ret, _, _ := procCallNextHookEx.Call(hook, uintptr(code), wParam, lParam)
	return ret
}

func (p *windowsPlatform) emit(out chan<- event.InputEvent, e event.InputEvent) {
	select {
	case out <- e:
	default:
	}
}

func (p *windowsPlatform) Inject(e event.InputEvent) error {
	switch e.Kind {
	case event.MoveRelative:
		return sendMouseInput(winMouseInput{DX: int32(e.DX), DY: int32(e.DY), Flags: mouseEventMove})
	case event.MoveAbsolute:
		width, _, _ := procGetSystemMetrics.Call(0)
		height, _, _ := procGetSystemMetrics.Call(1)
		x := int32(e.X * 65535 / float64(width))
		y := int32(e.Y * 65535 / float64(height))
		return sendMouseInput(winMouseInput{DX: x, DY: y, Flags: mouseEventMove | mouseEventAbsolute})
	case event.Button:
		flags := map[string]uint32{"left": mouseEventLDown, "middle": mouseEventMDown, "right": mouseEventRDown}[e.Button]
		if flags == 0 {
			return fmt.Errorf("unknown button %q", e.Button)
		}
		if !e.Pressed {
			flags <<= 1
		}
		return sendMouseInput(winMouseInput{Flags: flags})
	case event.Scroll:
		return sendMouseInput(winMouseInput{MouseData: uint32(int32(int(e.DY * 120))), Flags: mouseEventWheel})
	case event.Key:
		vk, ok := keyCode(e.Key)
		if !ok {
			return fmt.Errorf("unknown key %q", e.Key)
		}
		flags := uint32(0)
		if !e.Pressed {
			flags = keyEventKeyUp
		}
		err := sendKeyInput(winKeybdInput{Vk: vk, Flags: flags})
		if err != nil {
			return err
		}
		p.mu.Lock()
		if e.Pressed {
			p.held[e.Key] = true
		} else {
			delete(p.held, e.Key)
		}
		p.mu.Unlock()
		return nil
	default:
		return fmt.Errorf("unsupported Windows input %q", e.Kind)
	}
}

func sendMouseInput(mouse winMouseInput) error {
	input := winInput{Type: inputMouse}
	input.Data.Mouse = mouse
	ret, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&input)), unsafe.Sizeof(input))
	if ret != 1 {
		return err
	}
	return nil
}

func sendKeyInput(key winKeybdInput) error {
	input := winInput{Type: inputKeyboard}
	*(*winKeybdInput)(unsafe.Pointer(&input.Data)) = key
	ret, _, err := procSendInput.Call(1, uintptr(unsafe.Pointer(&input)), unsafe.Sizeof(input))
	if ret != 1 {
		return err
	}
	return nil
}

func (p *windowsPlatform) ReleaseAllKeys() error {
	p.mu.Lock()
	keys := make([]string, 0, len(p.held))
	for key := range p.held {
		keys = append(keys, key)
	}
	p.held = make(map[string]bool)
	p.mu.Unlock()
	for _, key := range keys {
		if vk, ok := keyCode(key); ok {
			_ = sendKeyInput(winKeybdInput{Vk: vk, Flags: keyEventKeyUp})
		}
	}
	return nil
}

func (p *windowsPlatform) Grab() error {
	position, err := p.CursorPosition()
	if err != nil {
		return err
	}
	var rect winRect
	callback := syscall.NewCallback(func(handle uintptr, _ uintptr, _ uintptr, _ uintptr) uintptr {
		info := winMonitorInfo{Size: uint32(unsafe.Sizeof(winMonitorInfo{}))}
		ret, _, _ := procGetMonitorInfoW.Call(handle, uintptr(unsafe.Pointer(&info)))
		if ret != 0 && position.X >= float64(info.Monitor.Left) && position.X < float64(info.Monitor.Right) && position.Y >= float64(info.Monitor.Top) && position.Y < float64(info.Monitor.Bottom) {
			rect = info.Monitor
		}
		return 1
	})
	_, _, _ = procEnumDisplayMonitors.Call(0, 0, callback, 0)
	if rect.Right <= rect.Left {
		return nil
	}
	ret, _, err := procClipCursor.Call(uintptr(unsafe.Pointer(&rect)))
	if ret == 0 {
		return err
	}
	return nil
}

func (p *windowsPlatform) Ungrab() error {
	ret, _, err := procClipCursor.Call(0)
	if ret == 0 {
		return err
	}
	return nil
}

func (p *windowsPlatform) Clipboard() Clipboard { return &windowsClipboard{} }

func (p *windowsPlatform) Close() error {
	p.closeOnce.Do(func() { _ = p.StopCapture() })
	return nil
}

type windowsClipboard struct{}

func (c *windowsClipboard) Read() (string, error) {
	ret, _, err := procOpenClipboard.Call(0)
	if ret == 0 {
		return "", err
	}
	defer func() { _, _, _ = procCloseClipboard.Call() }()
	handle, _, err := procGetClipboardData.Call(cfUnicodeText)
	if handle == 0 {
		return "", err
	}
	pointer, _, err := procGlobalLock.Call(handle)
	if pointer == 0 {
		return "", err
	}
	defer func() { _, _, _ = procGlobalUnlock.Call(handle) }()
	size, _, _ := procGlobalSize.Call(handle)
	units := unsafe.Slice((*uint16)(unsafe.Pointer(pointer)), int(size/2))
	end := len(units)
	for i, unit := range units {
		if unit == 0 {
			end = i
			break
		}
	}
	return string(utf16.Decode(units[:end])), nil
}

func (c *windowsClipboard) Write(value string) error {
	ret, _, err := procOpenClipboard.Call(0)
	if ret == 0 {
		return err
	}
	defer func() { _, _, _ = procCloseClipboard.Call() }()
	if ret, _, err = procEmptyClipboard.Call(); ret == 0 {
		return err
	}
	units := utf16.Encode([]rune(value))
	size := uintptr(len(units)+1) * 2
	handle, _, err := procGlobalAlloc.Call(gmemMoveable, size)
	if handle == 0 {
		return err
	}
	pointer, _, err := procGlobalLock.Call(handle)
	if pointer == 0 {
		_, _, _ = procGlobalFree.Call(handle)
		return err
	}
	copy(unsafe.Slice((*uint16)(unsafe.Pointer(pointer)), len(units)), units)
	unsafe.Slice((*uint16)(unsafe.Pointer(pointer)), len(units)+1)[len(units)] = 0
	_, _, _ = procGlobalUnlock.Call(handle)
	ret, _, err = procSetClipboardData.Call(cfUnicodeText, handle)
	if ret == 0 {
		_, _, _ = procGlobalFree.Call(handle)
		return err
	}
	return nil
}

func inputTimestamp() int64 { return time.Now().UnixMilli() }

func keyCode(name string) (uint16, bool) {
	codes := map[string]uint16{
		"a": 0x41, "b": 0x42, "c": 0x43, "d": 0x44, "e": 0x45, "f": 0x46, "g": 0x47,
		"h": 0x48, "i": 0x49, "j": 0x4A, "k": 0x4B, "l": 0x4C, "m": 0x4D, "n": 0x4E,
		"o": 0x4F, "p": 0x50, "q": 0x51, "r": 0x52, "s": 0x53, "t": 0x54, "u": 0x55,
		"v": 0x56, "w": 0x57, "x": 0x58, "y": 0x59, "z": 0x5A,
		"0": 0x30, "1": 0x31, "2": 0x32, "3": 0x33, "4": 0x34, "5": 0x35, "6": 0x36,
		"7": 0x37, "8": 0x38, "9": 0x39,
		"space": 0x20, "enter": 0x0D, "escape": 0x1B, "shift": 0x10, "ctrl": 0x11,
		"alt": 0x12, "super": 0x5B, "left": 0x25, "up": 0x26, "right": 0x27, "down": 0x28,
	}
	code, ok := codes[name]
	return code, ok
}

func keyName(code uint16) (string, bool) {
	names := map[uint16]string{
		0x20: "space", 0x0D: "enter", 0x1B: "escape", 0x10: "shift", 0x11: "ctrl",
		0x12: "alt", 0x5B: "super", 0x25: "left", 0x26: "up", 0x27: "right", 0x28: "down",
	}
	if name, ok := names[code]; ok {
		return name, true
	}
	if code >= 0x41 && code <= 0x5A {
		return string(rune(code - 'A' + 'a')), true
	}
	if code >= 0x30 && code <= 0x39 {
		return string(rune(code)), true
	}
	return "", false
}
