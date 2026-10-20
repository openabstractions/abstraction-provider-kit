package noreplace_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity/noreplace"
	kit "github.com/openabstractions/abstraction-provider-kit/go/noreplace"
)

func TestRenameNewKeepsThePublishedKitCall(t *testing.T) {
	for _, call := range []struct {
		name string
		move func(string, string) error
	}{
		{"identity", identity.RenameNew},
		{"provider kit", kit.RenameNew},
	} {
		t.Run(call.name, func(t *testing.T) {
			dir := t.TempDir()
			from, to := filepath.Join(dir, "staged"), filepath.Join(dir, "published")
			if err := os.WriteFile(from, []byte("first"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := call.move(from, to); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(from, []byte("second"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := call.move(from, to); !errors.Is(err, fs.ErrExist) {
				t.Fatalf("an occupied destination returned %v", err)
			}
			for path, want := range map[string]string{from: "second", to: "first"} {
				if data, err := os.ReadFile(path); err != nil || string(data) != want {
					t.Fatalf("%s changed: %q, %v", path, data, err)
				}
			}
		})
	}
}
