package gitx

import "testing"

func TestMerge3(t *testing.T) {
	base := "# Home\n\n## Recent\n\n- [[Old post]]\n\nFooter\n"
	ours := "# Home\n\n## Recent\n\n- [[New post]]\n- [[Old post]]\n\nFooter\n" // the draft adds a link
	theirs := "# Home!\n\n## Recent\n\n- [[Old post]]\n\nFooter, updated\n"     // main changed elsewhere
	got, err := Merge3(base, ours, theirs)
	want := "# Home!\n\n## Recent\n\n- [[New post]]\n- [[Old post]]\n\nFooter, updated\n"
	if err != nil || got != want {
		t.Fatalf("Merge3 = %q, %v; want %q", got, err, want)
	}
	if got, _ := Merge3(base, base, theirs); got != theirs {
		t.Errorf("unchanged ours should take theirs")
	}
	if got, _ := Merge3(base, ours, base); got != ours {
		t.Errorf("unchanged theirs should take ours")
	}
}
