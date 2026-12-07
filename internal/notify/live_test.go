package notify

import (
	"os"
	"testing"
)

func TestLiveSend(t *testing.T) {
	if os.Getenv("NOTIFY_LIVE") == "" {
		t.Skip("set NOTIFY_LIVE=1 to show a notification")
	}
	if err := Send("chronicle", "chronicle test", "Desktop notifications now go over D-Bus (no notify-send)."); err != nil {
		t.Fatal(err)
	}
}
