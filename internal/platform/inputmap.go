package platform

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/karyadgtl/crossmouse/internal/event"
)

// Key names are shared by every backend so a key captured on one platform
// keeps its name when it is injected on another. Codes are evdev (EIS),
// Windows virtual-key and X11 keysym respectively.
type keyMapping struct {
	name   string
	evdev  uint32
	vk     uint16
	keysym uint32
}

var keyMappings = []keyMapping{
	{"escape", 1, 0x1B, 0xff1b},
	{"1", 2, 0x31, '1'}, {"2", 3, 0x32, '2'}, {"3", 4, 0x33, '3'},
	{"4", 5, 0x34, '4'}, {"5", 6, 0x35, '5'}, {"6", 7, 0x36, '6'},
	{"7", 8, 0x37, '7'}, {"8", 9, 0x38, '8'}, {"9", 10, 0x39, '9'},
	{"0", 11, 0x30, '0'}, {"minus", 12, 0xBD, 0x2d}, {"equal", 13, 0xBB, 0x3d},
	{"backspace", 14, 0x08, 0xff08}, {"tab", 15, 0x09, 0xff09},
	{"q", 16, 0x51, 'q'}, {"w", 17, 0x57, 'w'}, {"e", 18, 0x45, 'e'},
	{"r", 19, 0x52, 'r'}, {"t", 20, 0x54, 't'}, {"y", 21, 0x59, 'y'},
	{"u", 22, 0x55, 'u'}, {"i", 23, 0x49, 'i'}, {"o", 24, 0x4F, 'o'},
	{"p", 25, 0x50, 'p'}, {"left-bracket", 26, 0xDB, 0x5b},
	{"right-bracket", 27, 0xDD, 0x5d}, {"enter", 28, 0x0D, 0xff0d},
	{"ctrl", 29, 0x11, 0xffe3},
	{"a", 30, 0x41, 'a'}, {"s", 31, 0x53, 's'}, {"d", 32, 0x44, 'd'},
	{"f", 33, 0x46, 'f'}, {"g", 34, 0x47, 'g'}, {"h", 35, 0x48, 'h'},
	{"j", 36, 0x4A, 'j'}, {"k", 37, 0x4B, 'k'}, {"l", 38, 0x4C, 'l'},
	{"semicolon", 39, 0xBA, 0x3b}, {"apostrophe", 40, 0xDE, 0x27},
	{"grave", 41, 0xC0, 0x60}, {"shift", 42, 0x10, 0xffe1},
	{"backslash", 43, 0xDC, 0x5c},
	{"z", 44, 0x5A, 'z'}, {"x", 45, 0x58, 'x'}, {"c", 46, 0x43, 'c'},
	{"v", 47, 0x56, 'v'}, {"b", 48, 0x42, 'b'}, {"n", 49, 0x4E, 'n'},
	{"m", 50, 0x4D, 'm'}, {"comma", 51, 0xBC, 0x2c}, {"period", 52, 0xBE, 0x2e},
	{"slash", 53, 0xBF, 0x2f}, {"alt", 56, 0x12, 0xffe9}, {"space", 57, 0x20, 0x20},
	{"caps-lock", 58, 0x14, 0xffe5},
	{"f1", 59, 0x70, 0xffbe}, {"f2", 60, 0x71, 0xffbf},
	{"f3", 61, 0x72, 0xffc0}, {"f4", 62, 0x73, 0xffc1},
	{"f5", 63, 0x74, 0xffc2}, {"f6", 64, 0x75, 0xffc3},
	{"f7", 65, 0x76, 0xffc4}, {"f8", 66, 0x77, 0xffc5},
	{"f9", 67, 0x78, 0xffc6}, {"f10", 68, 0x79, 0xffc7},
	{"f11", 69, 0x7A, 0xffc8}, {"f12", 70, 0x7B, 0xffc9},
	{"home", 102, 0x24, 0xff50}, {"page-up", 104, 0x21, 0xff55},
	{"end", 107, 0x23, 0xff57}, {"page-down", 109, 0x22, 0xff56},
	{"insert", 110, 0x2D, 0xff63}, {"delete", 111, 0x2E, 0xffff},
	{"left", 105, 0x25, 0xff51}, {"up", 103, 0x26, 0xff52},
	{"right", 106, 0x27, 0xff53}, {"down", 108, 0x28, 0xff54},
	{"super", 125, 0x5B, 0xffeb},
}

var (
	eisCodeByName   = map[string]uint32{}
	eisNameByCode   = map[uint32]string{}
	winVKByName     = map[string]uint16{}
	winNameByVK     = map[uint16]string{}
	x11SymByName    = map[string]uint32{}
	x11NameBySymbol = map[uint32]string{}
)

func init() {
	for _, k := range keyMappings {
		eisCodeByName[k.name] = k.evdev
		eisNameByCode[k.evdev] = k.name
		winVKByName[k.name] = k.vk
		if _, exists := winNameByVK[k.vk]; !exists {
			winNameByVK[k.vk] = k.name
		}
		x11SymByName[k.name] = k.keysym
		x11NameBySymbol[k.keysym] = k.name
	}
	// Right-hand modifiers collapse onto the canonical left-hand names; the
	// v2 event schema has no separate names for them.
	eisNameByCode[54] = "shift"
	eisNameByCode[97] = "ctrl"
	eisNameByCode[100] = "alt"
	winNameByVK[0x5C] = "super"
	x11NameBySymbol[0xffe2] = "shift"
	x11NameBySymbol[0xffe4] = "ctrl"
	x11NameBySymbol[0xffea] = "alt"
	x11NameBySymbol[0xffec] = "super"
	for sym := uint32('A'); sym <= 'Z'; sym++ {
		x11NameBySymbol[sym] = string(rune(sym - 'A' + 'a'))
	}
}

func eisKeyCode(name string) (uint32, bool) {
	code, ok := eisCodeByName[strings.ToLower(name)]
	return code, ok
}

func eisKeyName(code uint32) string {
	if name, ok := eisNameByCode[code]; ok {
		return name
	}
	return fmt.Sprintf("key-%d", code)
}

func winKeyCode(name string) (uint16, bool) {
	vk, ok := winVKByName[strings.ToLower(name)]
	return vk, ok
}

func winKeyName(vk uint16) (string, bool) {
	name, ok := winNameByVK[vk]
	return name, ok
}

func x11KeyName(sym uint32) string {
	if name, ok := x11NameBySymbol[sym]; ok {
		return name
	}
	return fmt.Sprintf("key-%x", sym)
}

// Canonical button names match across EIS evdev codes, Windows XBUTTON
// messages and X11 button numbers. Wheel motion is a Scroll event, not a
// button, on every backend.
type buttonMapping struct {
	name       string
	evdev      uint32
	x11        uint8
	winXButton uint32
}

var buttonMappings = []buttonMapping{
	{"left", 0x110, 1, 0},
	{"middle", 0x112, 2, 0},
	{"right", 0x111, 3, 0},
	{"back", 0x113, 8, 1},
	{"forward", 0x114, 9, 2},
}

var (
	eisButtonByName      = map[string]uint32{}
	eisButtonNameByCode  = map[uint32]string{}
	x11ButtonByName      = map[string]uint8{}
	x11ButtonNameByNum   = map[uint8]string{}
	winXButtonByName     = map[string]uint32{}
	winXButtonNameByData = map[uint32]string{}
)

func init() {
	for _, b := range buttonMappings {
		eisButtonByName[b.name] = b.evdev
		eisButtonNameByCode[b.evdev] = b.name
		x11ButtonByName[b.name] = b.x11
		x11ButtonNameByNum[b.x11] = b.name
		if b.winXButton != 0 {
			winXButtonByName[b.name] = b.winXButton
			winXButtonNameByData[b.winXButton] = b.name
		}
	}
	// evdev also exposes the logical forward/back codes.
	eisButtonNameByCode[0x115] = "forward"
	eisButtonNameByCode[0x116] = "back"
}

func eisButtonCode(name string) (uint32, bool) {
	if code, ok := eisButtonByName[name]; ok {
		return code, true
	}
	if strings.HasPrefix(name, "button-") {
		n, err := strconv.ParseUint(strings.TrimPrefix(name, "button-"), 10, 32)
		if err == nil {
			return uint32(n), true
		}
	}
	return 0, false
}

func eisButtonName(code uint32) string {
	if name, ok := eisButtonNameByCode[code]; ok {
		return name
	}
	return fmt.Sprintf("button-%d", code)
}

func x11ButtonCode(name string) (uint8, bool) {
	if button, ok := x11ButtonByName[name]; ok {
		return button, true
	}
	if strings.HasPrefix(name, "button-") {
		n, err := strconv.ParseUint(strings.TrimPrefix(name, "button-"), 10, 8)
		if err == nil && n > 0 {
			return uint8(n), true
		}
	}
	return 0, false
}

func x11ButtonName(detail uint8) string {
	if name, ok := x11ButtonNameByNum[detail]; ok {
		return name
	}
	return fmt.Sprintf("button-%d", detail)
}

func winXButtonName(data uint32) (string, bool) {
	name, ok := winXButtonNameByData[data&0xffff]
	return name, ok
}

const (
	inputMouse = 0

	mouseEventMove     = 0x0001
	mouseEventLDown    = 0x0002
	mouseEventLUp      = 0x0004
	mouseEventRDown    = 0x0008
	mouseEventRUp      = 0x0010
	mouseEventMDown    = 0x0020
	mouseEventMUp      = 0x0040
	mouseEventXDown    = 0x0080
	mouseEventXUp      = 0x0100
	mouseEventWheel    = 0x0800
	mouseEventHWheel   = 0x1000
	mouseEventAbsolute = 0x8000

	keyEventKeyUp = 0x0002

	winWheelUnits = 120
)

type winMouseInput struct {
	DX        int32
	DY        int32
	MouseData uint32
	Flags     uint32
	Time      uint32
	ExtraInfo uintptr
}

// winMouseInputsFor builds the SendInput payloads for one neutral event. A
// scroll with both axes needs two messages because Windows wheel events carry
// one axis each.
func winMouseInputsFor(e event.InputEvent, screenW, screenH int) ([]winMouseInput, error) {
	switch e.Kind {
	case event.MoveRelative:
		return []winMouseInput{{DX: int32(e.DX), DY: int32(e.DY), Flags: mouseEventMove}}, nil
	case event.MoveAbsolute:
		if screenW <= 0 || screenH <= 0 {
			return nil, fmt.Errorf("invalid Windows screen size %dx%d", screenW, screenH)
		}
		x := int32(e.X * 65535 / float64(screenW))
		y := int32(e.Y * 65535 / float64(screenH))
		return []winMouseInput{{DX: x, DY: y, Flags: mouseEventMove | mouseEventAbsolute}}, nil
	case event.Button:
		var flags uint32
		switch e.Button {
		case "left":
			flags = mouseEventLDown
		case "middle":
			flags = mouseEventMDown
		case "right":
			flags = mouseEventRDown
		default:
			data, ok := winXButtonByName[e.Button]
			if !ok {
				return nil, fmt.Errorf("unknown button %q", e.Button)
			}
			flags = mouseEventXDown
			if !e.Pressed {
				flags = mouseEventXUp
			}
			return []winMouseInput{{MouseData: data, Flags: flags}}, nil
		}
		if !e.Pressed {
			flags <<= 1
		}
		return []winMouseInput{{Flags: flags}}, nil
	case event.Scroll:
		var out []winMouseInput
		if e.DY != 0 {
			out = append(out, winMouseInput{MouseData: uint32(int32(int(e.DY * winWheelUnits))), Flags: mouseEventWheel})
		}
		if e.DX != 0 {
			out = append(out, winMouseInput{MouseData: uint32(int32(int(e.DX * winWheelUnits))), Flags: mouseEventHWheel})
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported Windows input %q", e.Kind)
	}
}

// parseX11InputEvent normalizes one 32-byte RECORD event. Wheel clicks are
// emitted on ButtonPress only; the matching ButtonRelease is discarded so a
// single physical click does not become two scroll steps.
func parseX11InputEvent(data []byte, keys map[uint8]string) (event.InputEvent, bool) {
	if len(data) < 24 {
		return event.InputEvent{}, false
	}
	detail := data[1]
	rootX := int16(binary.LittleEndian.Uint16(data[20:22]))
	rootY := int16(binary.LittleEndian.Uint16(data[22:24]))
	pressed := data[0] == 2 || data[0] == 4
	now := time.Now().UnixMilli()
	switch data[0] {
	case 2, 3:
		name := keys[detail]
		if name == "" {
			name = fmt.Sprintf("key-%d", detail)
		}
		return event.InputEvent{Kind: event.Key, Key: name, Pressed: pressed, Timestamp: now}, true
	case 4, 5:
		if detail >= 4 && detail <= 7 {
			if !pressed {
				return event.InputEvent{}, false
			}
			e := event.InputEvent{Kind: event.Scroll, Timestamp: now}
			switch detail {
			case 4:
				e.DY = 1
			case 5:
				e.DY = -1
			case 6:
				e.DX = -1
			case 7:
				e.DX = 1
			}
			return e, true
		}
		return event.InputEvent{Kind: event.Button, Button: x11ButtonName(detail), Pressed: pressed, X: float64(rootX), Y: float64(rootY), Timestamp: now}, true
	case 6:
		return event.InputEvent{Kind: event.MoveAbsolute, X: float64(rootX), Y: float64(rootY), Timestamp: now}, true
	default:
		return event.InputEvent{}, false
	}
}
