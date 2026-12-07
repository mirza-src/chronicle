package gitx

import (
	"fmt"

	"github.com/sergi/go-diff/diffmatchpatch"
)

// Merge3 carries the change from base to ours over to theirs: the result is
// theirs with our edits applied. When one side didn't change, the other side
// wins outright; otherwise our edits are applied as patches, which fails on
// overlapping edits.
func Merge3(base, ours, theirs string) (string, error) {
	switch {
	case ours == base:
		return theirs, nil
	case theirs == base || theirs == ours:
		return ours, nil
	}
	dmp := diffmatchpatch.New()
	patches := dmp.PatchMake(base, ours)
	out, applied := dmp.PatchApply(patches, theirs)
	for i, ok := range applied {
		if !ok {
			return "", fmt.Errorf("conflict: edit %d of %d does not apply", i+1, len(applied))
		}
	}
	return out, nil
}
