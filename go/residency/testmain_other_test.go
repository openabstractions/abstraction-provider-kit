//go:build !windows

package residency

import (
	"os"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/internal/personfolders"
)

// TestMain runs the tests with per-user folders in a temporary directory; on
// Windows the TestMain of residency_windows_test.go does.
func TestMain(m *testing.M) { os.Exit(personfolders.Main(m)) }
