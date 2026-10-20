package enginebuild

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

type openACL struct{}

func (openACL) Restrict([]string) error                  { return nil }
func (openACL) Check(string, *programfiles.Handle) error { return nil }

func packageFile(t *testing.T, root, rel string, data []byte) engine.PackageFile {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return engine.PackageFile{Path: rel, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
}

func TestCheckProvesExactlyTheBuildFiles(t *testing.T) {
	root, state := t.TempDir(), t.TempDir()
	build := engine.EngineBuild{Program: "engine.exe",
		Files:   []engine.PackageFile{packageFile(t, root, "engine.exe", []byte("engine"))},
		Runtime: &engine.Redistributable{Name: "vc", Files: []engine.PackageFile{packageFile(t, root, "vcruntime140.dll", []byte("runtime"))}}}
	v := programfiles.NewVerifier(programfiles.Options{ACL: openACL{}})
	record := filepath.Join(state, "engine.record")
	if err := Check(t.Context(), v, "engine", root, record, build); err != nil {
		t.Fatalf("the installed build: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "extra.dll"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Check(t.Context(), v, "engine", root, record, build); !errors.Is(err, programfiles.ErrMismatch) {
		t.Fatalf("a file the build does not list: %v", err)
	}
	if err := Check(t.Context(), v, "engine", root, record, engine.EngineBuild{}); err == nil {
		t.Fatal("a build with no files was accepted")
	}
}

func TestATreeManifestListsTheRestOfTheTree(t *testing.T) {
	root, state := t.TempDir(), t.TempDir()
	lib := packageFile(t, root, "lib/site.py", []byte("site"))
	tm, err := json.Marshal(map[string]any{"files": []map[string]any{{"path": lib.Path, "size": lib.Size, "sha256": lib.SHA256}}})
	if err != nil {
		t.Fatal(err)
	}
	build := engine.EngineBuild{Program: "python.exe", Files: []engine.PackageFile{
		packageFile(t, root, "python.exe", []byte("python")), packageFile(t, root, TreeManifestName, tm)}}
	v := programfiles.NewVerifier(programfiles.Options{ACL: openACL{}})
	record := filepath.Join(state, "python.record")
	hold, err := Launch(t.Context(), v, "python", root, record, build)
	if err != nil {
		t.Fatalf("the installed tree: %v", err)
	}
	if err := hold.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := CheckRepairing(t.Context(), v, "python", root, record, build, io.Discard); err != nil {
		t.Fatalf("the repairing check: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "lib", "site.py"), []byte("evil"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Check(t.Context(), v, "python", root, filepath.Join(state, "fresh.record"), build); !errors.Is(err, programfiles.ErrMismatch) {
		t.Fatalf("a changed listed file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, TreeManifestName), []byte(`{"files":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Check(t.Context(), v, "python", root, record, build); !errors.Is(err, programfiles.ErrMismatch) {
		t.Fatalf("a rewritten tree manifest: %v", err)
	}
}
