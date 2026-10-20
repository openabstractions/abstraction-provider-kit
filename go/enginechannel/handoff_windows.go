//go:build windows

package enginechannel

import (
	"errors"
	"strconv"

	"github.com/openabstractions/abstraction-identity/listen"
	"golang.org/x/sys/windows"
)

// NewHandoff makes the channel on OA IPC's named-pipe transport: one
// instance under a random name that admits one client, whose client end this
// process opened and the engine inherits (identity listen.HandedPipe).
func NewHandoff() (*Handoff, error) {
	server, client, err := listen.HandedPipe()
	if err != nil {
		return nil, err
	}
	if err := windows.SetHandleInformation(client, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		return nil, errors.Join(err, windows.CloseHandle(client), server.Close())
	}
	return &Handoff{
		conn:    server,
		env:     strconv.FormatUint(uint64(client), 10),
		inherit: []uintptr{uintptr(client)},
		engine:  func() error { return windows.CloseHandle(client) },
	}, nil
}
