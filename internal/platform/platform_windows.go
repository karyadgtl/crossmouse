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
	wmXButtonDown = 0x020B
	wmXButtonUp   = 0x020C
	wmMouseHWheel = 0x020E
	wmStopCapture = 0x8001

	inputKeyboard = 1

	injectedFlag = 0x10

	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procGetCursorPos        = user32.NewProc("GetCursorPos")
	procSetCursorPos        = user32.NewProc("SetCursorPos")
	procShowCursor          = user32.NewProc("ShowCursor")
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
	grabbed       bool
	cursorHidden  bool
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
		p.mu.Lock()
		grabbed := p.grabbed
		p.mu.Unlock()
		if grabbed && data.Flags&injectedFlag == 0 {
			return 1
		}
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
		case wmMouseHWheel:
			delta := int16(data.MouseData >> 16)
			p.emit(out, event.InputEvent{Kind: event.Scroll, DX: float64(delta) / 120, Timestamp: now})
		case wmXButtonDown, wmXButtonUp:
			if button, ok := winXButtonName(data.MouseData); ok {
				p.emit(out, event.InputEvent{Kind: event.Button, Button: button, Pressed: wParam == wmXButtonDown, Timestamp: now})
			}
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
		p.mu.Lock()
		grabbed := p.grabbed
		p.mu.Unlock()
		if grabbed && data.Flags&injectedFlag == 0 {
			return 1
		}
		if key, ok := winKeyName(uint16(data.Vk)); ok {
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
	if e.Kind == event.Key {
		vk, ok := winKeyCode(e.Key)
		if !ok {
			return fmt.Errorf("unknown key %q", e.Key)
		}
		flags := uint32(0)
		if !e.Pressed {
			flags = keyEventKeyUp
		}
		if err := sendKeyInput(winKeybdInput{Vk: vk, Flags: flags}); err != nil {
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
	}
	var screenW, screenH int
	if e.Kind == event.MoveAbsolute {
		width, _, _ := procGetSystemMetrics.Call(0)
		height, _, _ := procGetSystemMetrics.Call(1)
		screenW, screenH = int(width), int(height)
	}
	moves, err := winMouseInputsFor(e, screenW, screenH)
	if err != nil {
		return err
	}
	for _, move := range moves {
		if err := sendMouseInput(move); err != nil {
			return err
		}
	}
	return nil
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
		if vk, ok := winKeyCode(key); ok {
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
	p.mu.Lock()
	p.grabbed = true
	p.mu.Unlock()
	return nil
}

func (p *windowsPlatform) Ungrab() error {
	ret, _, err := procClipCursor.Call(0)
	p.mu.Lock()
	p.grabbed = false
	p.mu.Unlock()
	if ret == 0 {
		return err
	}
	return nil
}

func (p *windowsPlatform) HideCursor() error {
	p.mu.Lock()
	hidden := p.cursorHidden
	p.cursorHidden = true
	p.mu.Unlock()
	if hidden {
		return nil
	}
	procShowCursor.Call(0)
	return nil
}

func (p *windowsPlatform) ShowCursor() error {
	p.mu.Lock()
	hidden := p.cursorHidden
	p.cursorHidden = false
	p.mu.Unlock()
	if !hidden {
		return nil
	}
	procShowCursor.Call(1)
	return nil
}

func (p *windowsPlatform) Clipboard() Clipboard { return &windowsClipboard{} }

func (p *windowsPlatform) Close() error {
	p.closeOnce.Do(func() {
		_ = p.Ungrab()
		_ = p.ShowCursor()
		_ = p.StopCapture()
	})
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
