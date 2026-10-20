// Package noreplace preserves the provider kit's move to a free name.
package noreplace

import "github.com/openabstractions/abstraction-identity/noreplace"

// RenameNew moves from to to if the destination name is free. On Windows,
// the move stays on the same volume.
//
// Deprecated: use github.com/openabstractions/abstraction-identity/noreplace.RenameNew.
func RenameNew(from, to string) error { return noreplace.RenameNew(from, to) }
