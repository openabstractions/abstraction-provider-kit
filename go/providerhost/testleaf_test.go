package providerhost

import (
	"testing"

	"github.com/openabstractions/abstraction-identity/listen"
)

// useTestLeaf gives the next designated host this test makes a runtime leaf
// that this process admits itself on and that calls to endpoint reach.
func useTestLeaf(t *testing.T, endpoint string) {
	t.Helper()
	done, err := listen.UseTestRuntimeLeaf(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
}
