package providerhost

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

func TestPrepareStateFolderUsesDefaultForServingUNCOnly(t *testing.T) {
	const remote = `\\unused.invalid\fixture\gpu`
	fallback := filepath.Join(t.TempDir(), "default")
	resolve := func(arg string) (string, error) {
		if arg == "" {
			return fallback, nil
		}
		return arg, nil
	}
	if got, err := PrepareStateFolder(remote, resolve, nil); got != "" || !errors.Is(err, identity.ErrNotLocalPath) {
		t.Fatalf("explicit operation on UNC must refuse: %q, %v", got, err)
	}
	if _, err := os.Stat(fallback); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("refused operation prepared an alternate folder: %v", err)
	}
	var reports []string
	got, err := PrepareStateFolder(remote, resolve, func(err error) { reports = append(reports, err.Error()) })
	if err != nil {
		t.Fatal(err)
	}
	a, errA := os.Stat(fallback)
	b, errB := os.Stat(got)
	if errA != nil || errB != nil || !os.SameFile(a, b) || !b.IsDir() {
		t.Fatalf("serving state did not reach the existing local default: %q, %v, %v", got, errA, errB)
	}
	want := fmt.Sprintf("%q: provider state must be on this machine's own disk", remote)
	if len(reports) != 1 || reports[0] != want {
		t.Fatalf("expected one named locality report: %q", reports)
	}
}
