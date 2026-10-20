//go:build !windows

package enginechannel

import (
	"errors"
	"os"
)

// NewHandoff makes the channel as two pipes, one each way; the engine
// inherits its ends as descriptors 3 (it reads) and 4 (it writes).
func NewHandoff() (*Handoff, error) {
	engineReads, launcherWrites, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	launcherReads, engineWrites, err := os.Pipe()
	if err != nil {
		return nil, errors.Join(err, engineReads.Close(), launcherWrites.Close())
	}
	return &Handoff{
		conn:   pipeConn{r: launcherReads, w: launcherWrites},
		env:    "3,4",
		files:  []*os.File{engineReads, engineWrites},
		engine: func() error { return errors.Join(engineReads.Close(), engineWrites.Close()) },
	}, nil
}

// pipeConn is the launcher's end: one pipe it reads, one it writes.
type pipeConn struct {
	r, w *os.File
}

func (p pipeConn) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p pipeConn) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p pipeConn) Close() error                { return errors.Join(p.r.Close(), p.w.Close()) }
