package agent

import (
	"os"
	"testing"
	"time"
)

// The box's zone is time.Local. The tests are written in UTC and put the box
// there, so they read the same whichever zone the machine running them is in.
func TestMain(m *testing.M) {
	time.Local = time.UTC
	os.Exit(m.Run())
}

// boxIn puts the box in loc for one test.
func boxIn(t *testing.T, loc *time.Location) {
	t.Helper()
	was := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = was })
}
