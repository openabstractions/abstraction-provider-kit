//go:build !windows

package residency

import "errors"

// CardAdapter answers errors.ErrUnsupported off Windows: Linux vk_fd
// lending takes its own ruling (architect ruling 2026-11-24, 4e).
func CardAdapter(string) ([8]byte, error) { return [8]byte{}, errors.ErrUnsupported }
