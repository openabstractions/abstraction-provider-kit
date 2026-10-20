package vulkan

import (
	"os"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/internal/personfolders"
)

// childEnv makes the test binary the importing child of the live test: it
// imports the handles its parent placed in it, reads them back and exits.
const childEnv = "OA_VULKAN_IMPORT_CHILD"

// reexportChildEnv makes the test binary the re-exporting child of
// TestLiveReadOnlyImportCannotBeReExportedWritable.
const reexportChildEnv = "OA_VULKAN_REEXPORT_CHILD"

// TestMain runs the tests with per-user folders in a temporary directory,
// or the live test's importing child.
func TestMain(m *testing.M) {
	if os.Getenv(childEnv) == "1" {
		os.Exit(importChild())
	}
	if os.Getenv(reexportChildEnv) == "1" {
		os.Exit(reexportChild())
	}
	os.Exit(personfolders.Main(m))
}
