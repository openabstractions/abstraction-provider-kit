package box

import (
	"errors"
	"time"
)

// ErrJobRootUnavailable means the live original member of the peer's box job
// could not be proven.
var ErrJobRootUnavailable = errors.New("box: the peer's original job root is unavailable")

// JobRoot names the original process through the OS and its observed image.
// Keep and Revision are the launch's recorded registration when one was
// supplied. WithJobRoot checks both pinned processes again before returning.
type JobRoot struct {
	PID      int
	Started  time.Time
	Program  string
	Keep     string
	Revision string
}
