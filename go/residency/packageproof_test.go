package residency

import (
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/modelpack"
)

// A loan whose section comes from a package reads its release byte from
// the package proof's outcome: p at once for a package proven once here, p
// after its proof, u when the proof was deferred on battery, queued behind
// another package's, stopped by a read error or stopped otherwise, and no
// byte while the proof runs or once it found damage (the loan then ends
// with a cause).
func TestAPackageProofReleasesItsLoans(t *testing.T) {
	for _, c := range []struct {
		name    string
		trusted bool
		told    bool
		outcome modelpack.ProofOutcome
		want    byte
	}{
		{"proven once here", true, true, 0, endedProven},
		{"proof running", false, true, 0, 0},
		{"proven", false, true, modelpack.ProofProven, endedProven},
		{"damaged", false, true, modelpack.ProofDamaged, 0},
		{"deferred on battery", false, true, modelpack.ProofDeferred, endedUnproven},
		{"queued behind another package", false, true, modelpack.ProofQueued, endedUnproven},
		{"read failed", false, true, modelpack.ProofReadFailed, endedUnproven},
		{"stopped", false, true, modelpack.ProofStopped, endedUnproven},
		{"no proof that tells the lender", false, false, 0, endedUnproven},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := &resident{trusted: c.trusted, told: c.told}
			r.outcome.Store(int32(c.outcome))
			if got := releaseByte(&lent{awaiting: true, unproven: []*resident{r}}); got != c.want {
				t.Fatalf("release byte %q, want %q", got, c.want)
			}
		})
	}
}

// A loan of a package never proven here waits for the check that ran
// beside its fill: no release byte while it runs, p once it passed, and no
// byte once it found the package or the copy in memory damaged (the loan
// then ends with d).
func TestAFirstMeetingLoanWaitsForItsCheck(t *testing.T) {
	for _, c := range []struct {
		outcome modelpack.ProofOutcome
		want    byte
	}{{0, 0}, {modelpack.ProofProven, endedProven}, {modelpack.ProofDamaged, 0}, {modelpack.ProofCopyDamaged, 0}} {
		r := &resident{told: true}
		r.outcome.Store(int32(c.outcome))
		if got := releaseByte(&lent{awaiting: true, unproven: []*resident{r}}); got != c.want {
			t.Fatalf("outcome %d: release byte %q, want %q", c.outcome, got, c.want)
		}
	}
}
