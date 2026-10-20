package modelpack

import (
	"context"

	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

type FillReport = packs.FillReport

type FixedDevice = packs.FixedDevice

const FixedSlot = packs.FixedSlot

func CheckFixedDevice(ctx context.Context, dev FixedDevice) error {
	return packs.CheckFixedDevice(ctx, dev)
}
