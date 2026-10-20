//go:build !windows

package residency

import (
	"errors"
	"fmt"

	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
)

// errNoDeviceForm says the model gets no device form; its loans are stage
// 2c's. The reason is wrapped.
var errNoDeviceForm = errors.New("residency: no device form")

// heldFile is Windows' alone: Linux vk_fd lending takes its own ruling
// (architect ruling 2026-11-24, 4e).
type heldFile struct{}

func openHeldFile(modelfiles.Extent) (*heldFile, error) {
	return nil, fmt.Errorf("%w: %w", errNoDeviceForm, errors.ErrUnsupported)
}

func (*heldFile) Section() uintptr                  { return 0 }
func (*heldFile) ReadAt([]byte, int64) (int, error) { return 0, errors.ErrUnsupported }
func (*heldFile) Close()                            {}
func (*heldFile) binding() (string, error, error)   { return "", nil, errors.ErrUnsupported }
