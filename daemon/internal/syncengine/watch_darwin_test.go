package syncengine

import (
	"testing"

	"github.com/rjeczalik/notify"
)

func TestLost(t *testing.T) {
	for _, event := range lostEvents {
		if !lost(event) {
			t.Errorf("%v doesn't count as lost", event)
		}
	}
	for _, event := range []notify.Event{notify.Create, notify.Remove, notify.Write, notify.Rename} {
		if lost(event) {
			t.Errorf("%v counts as lost", event)
		}
	}
}

func TestWithin(t *testing.T) {
	for _, test := range []struct {
		root, path, want string
		inside           bool
	}{
		{"/a", "/a", "", true},
		{"/a", "/a/b/c", "b/c", true},
		{"/a", "/ab", "/ab", false},
		{"/", "/b", "b", true},
	} {
		if got, inside := within(test.root, test.path); inside != test.inside || inside && got != test.want {
			t.Errorf("%s in %s: got %q, %t", test.path, test.root, got, inside)
		}
	}
}
