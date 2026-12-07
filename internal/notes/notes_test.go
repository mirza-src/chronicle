package notes

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAppendKeepsDateOrder(t *testing.T) {
	r := Repo{Dir: t.TempDir()}
	if err := r.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	d := func(day int) time.Time { return time.Date(2026, 11, day, 10, 0, 0, 0, time.Local) }
	for _, day := range []int{20, 5, 12} { // processed newest first, or out of order
		if err := r.Append(context.Background(), "e", "Effort", Entry{When: d(day), Session: "s", Title: "day " + time.Month(11).String(), Summary: d(day).Format("02")}); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(r.EffortPath("e"))
	s := string(b)
	i5, i12, i20 := strings.Index(s, "2026-11-05"), strings.Index(s, "2026-11-12"), strings.Index(s, "2026-11-20")
	if !(i5 > 0 && i5 < i12 && i12 < i20) {
		t.Fatalf("entries not in date order:\n%s", s)
	}
	if strings.Count(s, "title:") != 1 {
		t.Fatalf("header duplicated:\n%s", s)
	}
}
