// Package notify shows desktop notifications through the freedesktop
// notification service on the session D-Bus (no notify-send needed).
package notify

import (
	"github.com/godbus/dbus/v5"
)

// Send shows a notification. Without a session bus or notification daemon
// it returns an error the caller may ignore.
func Send(app, summary, body string) error {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return err
	}
	defer conn.Close()
	obj := conn.Object("org.freedesktop.Notifications", "/org/freedesktop/Notifications")
	return obj.Call("org.freedesktop.Notifications.Notify", 0,
		app, uint32(0), "", summary, body, []string{}, map[string]dbus.Variant{}, int32(-1)).Err
}
