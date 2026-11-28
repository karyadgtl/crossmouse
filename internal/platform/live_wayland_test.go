//go:build linux && live_wayland

package platform

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestLiveWaylandPortalSession(t *testing.T) {
	if os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" {
		t.Skip("DBUS_SESSION_BUS_ADDRESS is not set; run inside a Wayland session or scripts/live-wayland.sh")
	}
	conn, err := newDBusConnection()
	if err != nil {
		t.Skipf("cannot connect to session bus: %v", err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if _, err := conn.Call(ctx, "org.freedesktop.DBus", "/org/freedesktop/dbus", "org.freedesktop.DBus", "Hello", "", nil, nil); err != nil {
		t.Skipf("D-Bus Hello failed: %v", err)
	}

	const iface = "org.freedesktop.portal.InputCapture"
	version := portalVersion(ctx, conn, iface)
	if version == 0 {
		t.Skip("InputCapture portal is not available on the session bus")
	}
	t.Logf("InputCapture portal version %d", version)

	p := &waylandPlatform{dbus: conn, held: map[string]bool{}}
	var results map[string]any
	if version >= 2 {
		reply, err := conn.Call(ctx, portalDestination, portalPath, iface, "CreateSession2", "a{sv}", dbusEmptyDict(), nil)
		if err != nil {
			t.Skipf("CreateSession2 failed (no running compositor portal?): %v", err)
		}
		value, _, err := decodeDBusValue(reply.Body, 0, "a{sv}")
		if err != nil {
			t.Fatalf("decode CreateSession2 reply: %v", err)
		}
		results = value.(map[string]any)
	} else {
		options := marshalDBusDict([]dbusEntry{{Key: "capabilities", Sig: "u", Value: marshalDBusUint32(3)}})
		body := append(marshalDBusString(""), options...)
		response, err := p.request(ctx, iface, "CreateSession", "sa{sv}", body)
		if err != nil {
			t.Skipf("CreateSession failed (no running compositor portal?): %v", err)
		}
		results = response.results
	}
	session, _ := results["session_handle"].(string)
	if session == "" {
		t.Fatal("portal returned no session_handle")
	}
	t.Logf("created portal session %s", session)
	_, _ = conn.Call(ctx, portalDestination, portalPath, iface, "Close", "o", marshalDBusString(session), nil)
}
