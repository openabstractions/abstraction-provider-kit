//go:build !windows

package enginereceiver

import (
	"os"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/internal/personfolders"
)

// TestMain runs the tests with the person's per-user folders inside a
// temporary folder (personfolders.Main); Windows has its own TestMain.
func TestMain(m *testing.M) {
	os.Exit(personfolders.Main(m))
}
