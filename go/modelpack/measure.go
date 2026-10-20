package modelpack

import (
	"context"
	"time"

	packs "github.com/openabstractions/abstraction-storage/go/modelpack"
)

func MeasureRates(ctx context.Context, diskFile string, budget time.Duration) (Rates, error) {
	return packs.MeasureRates(ctx, diskFile, budget)
}
