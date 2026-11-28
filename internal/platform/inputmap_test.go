package platform

import (
	"encoding/binary"
	"testing"

	"github.com/karyadgtl/crossmouse/internal/event"
)

func TestEISKeyMappingTable(t *testing.T) {
	cases := []struct {
		name  string
		evdev uint32
	}{
		{"a", 30}, {"z", 44}, {"0", 11}, {"space", 57}, {"escape", 1},
		{"f1", 59}, {"f12", 70}, {"minus", 12}, {"equal", 13},
		{"left-bracket", 26}, {"right-bracket", 27}, {"semicolon", 39},
		{"apostrophe", 40}, {"grave", 41}, {"comma", 51}, {"period", 52},
		{"slash", 53}, {"backslash", 43}, {"home", 102}, {"end", 107},
		{"page-up", 104}, {"page-down", 109}, {"insert", 110}, {"delete", 111},
		{"tab", 15}, {"backspace", 14}, {"caps-lock", 58},
	}
	for _, tc := range cases {
		code, ok := eisKeyCode(tc.name)
		if !ok || code != tc.evdev {
			t.Errorf("eisKeyCode(%q) = %d, %v; want %d, true", tc.name, code, ok, tc.evdev)
		}
		if got := eisKeyName(tc.evdev); got != tc.name {
			t.Errorf("eisKeyName(%d) = %q; want %q", tc.evdev, got, tc.name)
		}
	}
	if got := eisKeyName(0x1234); got != "key-4660" {
		t.Errorf("unknown EIS key = %q; want key-4660", got)
	}
	if _, ok := eisKeyCode("not-a-key"); ok {
		t.Error("unknown EIS key was accepted")
	}
}

func TestWindowsKeyMappingTable(t *testing.T) {
	cases := []struct {
		name string
		vk   uint16
	}{
		{"a", 0x41}, {"z", 0x5A}, {"0", 0x30}, {"space", 0x20},
		{"f1", 0x70}, {"f12", 0x7B}, {"minus", 0xBD}, {"equal", 0xBB},
		{"left-bracket", 0xDB}, {"right-bracket", 0xDD}, {"semicolon", 0xBA},
		{"apostrophe", 0xDE}, {"grave", 0xC0}, {"comma", 0xBC}, {"period", 0xBE},
		{"slash", 0xBF}, {"backslash", 0xDC}, {"home", 0x24}, {"end", 0x23},
		{"page-up", 0x21}, {"page-down", 0x22}, {"insert", 0x2D}, {"delete", 0x2E},
		{"tab", 0x09}, {"backspace", 0x08}, {"caps-lock", 0x14},
	}
	for _, tc := range cases {
		vk, ok := winKeyCode(tc.name)
		if !ok || vk != tc.vk {
			t.Errorf("winKeyCode(%q) = %#x, %v; want %#x, true", tc.name, vk, ok, tc.vk)
		}
		if got, ok := winKeyName(tc.vk); !ok || got != tc.name {
			t.Errorf("winKeyName(%#x) = %q, %v; want %q, true", tc.vk, got, ok, tc.name)
		}
	}
	if got, ok := winKeyName(0x5C); !ok || got != "super" {
		t.Errorf("right Windows key = %q, %v; want super, true", got, ok)
	}
	if _, ok := winKeyCode("not-a-key"); ok {
		t.Error("unknown Windows key was accepted")
	}
}

func TestX11KeyMappingTable(t *testing.T) {
	cases := []struct {
		keysym uint32
		name   string
	}{
		{'a', "a"}, {'Z', "z"}, {'7', "7"}, {0x20, "space"},
		{0xffbe, "f1"}, {0xffc9, "f12"}, {0x2d, "minus"}, {0x3d, "equal"},
		{0x5b, "left-bracket"}, {0x5d, "right-bracket"}, {0x3b, "semicolon"},
		{0x27, "apostrophe"}, {0x60, "grave"}, {0x2c, "comma"}, {0x2e, "period"},
		{0x2f, "slash"}, {0x5c, "backslash"}, {0xff50, "home"}, {0xff57, "end"},
		{0xff55, "page-up"}, {0xff56, "page-down"}, {0xff63, "insert"}, {0xffff, "delete"},
		{0xff09, "tab"}, {0xff08, "backspace"},
	}
	for _, tc := range cases {
		if got := x11KeyName(tc.keysym); got != tc.name {
			t.Errorf("x11KeyName(%#x) = %q; want %q", tc.keysym, got, tc.name)
		}
	}
	if got := x11KeyName(0x1234); got != "key-1234" {
		t.Errorf("unknown X11 key = %q; want key-1234", got)
	}
}

func TestButtonMappingTable(t *testing.T) {
	cases := []struct {
		name       string
		evdev      uint32
		x11        uint8
		winXButton uint32
	}{
		{"left", 0x110, 1, 0},
		{"middle", 0x112, 2, 0},
		{"right", 0x111, 3, 0},
		{"back", 0x113, 8, 1},
		{"forward", 0x114, 9, 2},
	}
	for _, tc := range cases {
		if code, ok := eisButtonCode(tc.name); !ok || code != tc.evdev {
			t.Errorf("eisButtonCode(%q) = %d, %v; want %d, true", tc.name, code, ok, tc.evdev)
		}
		if got := eisButtonName(tc.evdev); got != tc.name {
			t.Errorf("eisButtonName(%d) = %q; want %q", tc.evdev, got, tc.name)
		}
		if code, ok := x11ButtonCode(tc.name); !ok || code != tc.x11 {
			t.Errorf("x11ButtonCode(%q) = %d, %v; want %d, true", tc.name, code, ok, tc.x11)
		}
		if got := x11ButtonName(tc.x11); got != tc.name {
			t.Errorf("x11ButtonName(%d) = %q; want %q", tc.x11, got, tc.name)
		}
		if tc.winXButton != 0 {
			if data, ok := winXButtonByName[tc.name]; !ok || data != tc.winXButton {
				t.Errorf("winXButtonByName[%q] = %d, %v; want %d, true", tc.name, data, ok, tc.winXButton)
			}
			if got, ok := winXButtonName(tc.winXButton); !ok || got != tc.name {
				t.Errorf("winXButtonName(%d) = %q, %v; want %q, true", tc.winXButton, got, ok, tc.name)
			}
		}
	}
	if got := eisButtonName(0x115); got != "forward" {
		t.Errorf("evdev BTN_FORWARD = %q; want forward", got)
	}
	if got := eisButtonName(0x116); got != "back" {
		t.Errorf("evdev BTN_BACK = %q; want back", got)
	}
	if code, ok := eisButtonCode("button-275"); !ok || code != 275 {
		t.Errorf("numeric EIS button = %d, %v; want 275, true", code, ok)
	}
	if code, ok := x11ButtonCode("button-12"); !ok || code != 12 {
		t.Errorf("numeric X11 button = %d, %v; want 12, true", code, ok)
	}
}

func TestWindowsMouseInputsForTable(t *testing.T) {
	cases := []struct {
		name    string
		event   event.InputEvent
		screenW int
		screenH int
		want    []winMouseInput
		wantErr bool
	}{
		{
			name:  "relative positive and negative deltas",
			event: event.InputEvent{Kind: event.MoveRelative, DX: 12, DY: -8},
			want:  []winMouseInput{{DX: 12, DY: -8, Flags: mouseEventMove}},
		},
		{
			name:  "relative zero delta",
			event: event.InputEvent{Kind: event.MoveRelative, DX: 0, DY: 0},
			want:  []winMouseInput{{Flags: mouseEventMove}},
		},
		{
			name:  "relative fractional delta truncates",
			event: event.InputEvent{Kind: event.MoveRelative, DX: 3.9, DY: -4.7},
			want:  []winMouseInput{{DX: 3, DY: -4, Flags: mouseEventMove}},
		},
		{
			name:    "absolute scaled to normalized coordinates",
			event:   event.InputEvent{Kind: event.MoveAbsolute, X: 960, Y: 540},
			screenW: 1920, screenH: 1080,
			want: []winMouseInput{{DX: 32767, DY: 32767, Flags: mouseEventMove | mouseEventAbsolute}},
		},
		{
			name:    "absolute rejects missing screen size",
			event:   event.InputEvent{Kind: event.MoveAbsolute, X: 10, Y: 10},
			wantErr: true,
		},
		{
			name:  "back button down",
			event: event.InputEvent{Kind: event.Button, Button: "back", Pressed: true},
			want:  []winMouseInput{{MouseData: 1, Flags: mouseEventXDown}},
		},
		{
			name:  "forward button up",
			event: event.InputEvent{Kind: event.Button, Button: "forward"},
			want:  []winMouseInput{{MouseData: 2, Flags: mouseEventXUp}},
		},
		{
			name:    "unknown button",
			event:   event.InputEvent{Kind: event.Button, Button: "nope"},
			wantErr: true,
		},
		{
			name:  "vertical wheel",
			event: event.InputEvent{Kind: event.Scroll, DY: -1},
			want:  []winMouseInput{{MouseData: ^uint32(119), Flags: mouseEventWheel}},
		},
		{
			name:  "horizontal wheel",
			event: event.InputEvent{Kind: event.Scroll, DX: 1},
			want:  []winMouseInput{{MouseData: 120, Flags: mouseEventHWheel}},
		},
		{
			name:  "both wheel axes need two messages",
			event: event.InputEvent{Kind: event.Scroll, DX: -1, DY: 1},
			want: []winMouseInput{
				{MouseData: 120, Flags: mouseEventWheel},
				{MouseData: ^uint32(119), Flags: mouseEventHWheel},
			},
		},
		{
			name:    "key is injected separately",
			event:   event.InputEvent{Kind: event.Key, Key: "f1", Pressed: true},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := winMouseInputsFor(tc.event, tc.screenW, tc.screenH)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("winMouseInputsFor: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d messages, want %d: %+v", len(got), len(tc.want), got)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("message %d = %+v; want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func x11RawEvent(kind, detail byte, x, y int16) []byte {
	data := make([]byte, 32)
	data[0] = kind
	data[1] = detail
	binary.LittleEndian.PutUint16(data[20:22], uint16(x))
	binary.LittleEndian.PutUint16(data[22:24], uint16(y))
	return data
}

func TestParseX11InputEventTable(t *testing.T) {
	keys := map[uint8]string{38: "f1"}
	cases := []struct {
		name string
		data []byte
		want event.InputEvent
		ok   bool
	}{
		{"wheel up press", x11RawEvent(4, 4, 10, 20), event.InputEvent{Kind: event.Scroll, DY: 1}, true},
		{"wheel up release is ignored", x11RawEvent(5, 4, 10, 20), event.InputEvent{}, false},
		{"wheel down press", x11RawEvent(4, 5, 10, 20), event.InputEvent{Kind: event.Scroll, DY: -1}, true},
		{"wheel down release is ignored", x11RawEvent(5, 5, 10, 20), event.InputEvent{}, false},
		{"wheel left press", x11RawEvent(4, 6, 10, 20), event.InputEvent{Kind: event.Scroll, DX: -1}, true},
		{"wheel right press", x11RawEvent(4, 7, 10, 20), event.InputEvent{Kind: event.Scroll, DX: 1}, true},
		{"back button", x11RawEvent(4, 8, 10, 20), event.InputEvent{Kind: event.Button, Button: "back", Pressed: true, X: 10, Y: 20}, true},
		{"forward button release", x11RawEvent(5, 9, 10, 20), event.InputEvent{Kind: event.Button, Button: "forward", X: 10, Y: 20}, true},
		{"unknown button keeps numeric name", x11RawEvent(4, 12, 10, 20), event.InputEvent{Kind: event.Button, Button: "button-12", Pressed: true, X: 10, Y: 20}, true},
		{"key press", x11RawEvent(2, 38, 10, 20), event.InputEvent{Kind: event.Key, Key: "f1", Pressed: true}, true},
		{"motion", x11RawEvent(6, 0, 640, 480), event.InputEvent{Kind: event.MoveAbsolute, X: 640, Y: 480}, true},
		{"other event is ignored", x11RawEvent(7, 0, 10, 20), event.InputEvent{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseX11InputEvent(tc.data, keys)
			if ok != tc.ok {
				t.Fatalf("ok = %v; want %v (event %+v)", ok, tc.ok, got)
			}
			if !ok {
				return
			}
			got.Timestamp, tc.want.Timestamp = 0, 0
			if got != tc.want {
				t.Errorf("event = %+v; want %+v", got, tc.want)
			}
		})
	}
}
