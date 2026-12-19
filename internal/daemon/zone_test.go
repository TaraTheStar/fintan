package daemon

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
