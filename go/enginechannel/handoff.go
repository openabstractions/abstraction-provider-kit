package enginechannel

import (
	"errors"
	"io"
	"os"
	"sync"
)

// A Handoff is a channel made for one engine's start. Pass Environment to
// the start's environment, and Inherit (Windows) or Files (elsewhere) to its
// handles; call Handed once the start returns, whether or not it succeeded.
type Handoff struct {
	conn    io.ReadWriteCloser
	env     string
	inherit []uintptr
	files   []*os.File
	once    sync.Once
	engine  func() error
}

// Environment is what the engine's environment adds: ABSTRACTION_ENGINE.
func (h *Handoff) Environment() []string { return []string{variable + "=" + prefix + h.env} }

// Inherit is the Windows handle the engine's start passes in its handle list.
func (h *Handoff) Inherit() []uintptr { return h.inherit }

// Files are the descriptors the engine's start passes as 3 and 4 outside
// Windows.
func (h *Handoff) Files() []*os.File { return h.files }

// Handed closes this process's copy of the engine's end. It is idempotent.
func (h *Handoff) Handed() error {
	var err error
	h.once.Do(func() { err = h.engine() })
	return err
}

// Channel starts running calls on this process's end.
func (h *Handoff) Channel(opts Options) *Channel { return New(h.conn, opts) }

// Close closes both ends; use it when the engine never started.
func (h *Handoff) Close() error { return errors.Join(h.Handed(), h.conn.Close()) }
