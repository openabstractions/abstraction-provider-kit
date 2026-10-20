package box

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

// TestARequestedFolderMayNotChangeWhatTheBoxRunsFrom: a start records the
// program's folder and its ReadExecute folders. A folder the app asks to
// change that is, holds or lies in one of them is refused before the person
// is asked and at the grant, and a kept requested grant that overlaps a
// later start's run-from folders is not given at that start (step 10b
// ruling S1).
func TestARequestedFolderMayNotChangeWhatTheBoxRunsFrom(t *testing.T) {
	f := newFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(f.bin, "boxed-app.exe")
	copyFile(t, self, program)
	plugins := filepath.Join(filepath.Dir(f.bin), "plugins")
	module := filepath.Join(plugins, "pkg")
	if err := os.MkdirAll(module, 0o700); err != nil {
		t.Fatal(err)
	}
	const app = "box-runfrom"
	s, err := Open(Options{Root: f.root, App: app, Workspace: f.workspace, Program: program, ReadExecute: []string{module}})
	if err != nil {
		t.Fatal(err)
	}
	dropProfile(t, s.Box().Profile)
	for _, folder := range []string{module, plugins, f.bin} {
		if err := CheckRequestedFolder(f.root, app, f.workspace, folder, sandbox.Modify, nil); err == nil {
			t.Errorf("CheckRequestedFolder admitted %s", folder)
		}
		id, err := identity.FileKey(folder)
		if err != nil {
			t.Fatal(err)
		}
		if err := GrantRequestedFolder(f.root, app, f.workspace, folder, sandbox.Modify, nil, id); err == nil {
			t.Errorf("GrantRequestedFolder gave %s", folder)
		}
		if err := s.Grant(folder, sandbox.Modify); err == nil {
			t.Errorf("Session.Grant gave %s", folder)
		}
	}
	if err := CheckRequestedFolder(f.root, app, f.workspace, f.other, sandbox.Modify, nil); err != nil {
		t.Fatalf("a separate folder: %v", err)
	}
	id, err := identity.FileKey(f.other)
	if err != nil {
		t.Fatal(err)
	}
	if err := GrantRequestedFolder(f.root, app, f.workspace, f.other, sandbox.Modify, nil, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// The next start runs from the folder the box was given: the kept
	// request is not given there.
	var diagnostics strings.Builder
	s, err = Open(Options{Root: f.root, App: app, Workspace: f.workspace, Program: program, ReadExecute: []string{f.other}, Diagnostics: &diagnostics})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !strings.Contains(diagnostics.String(), "which this box runs from") {
		t.Fatalf("no line for the skipped grant: %q", diagnostics.String())
	}
	if reached, err := sandbox.Reaches(f.other, s.SID(), sandbox.Modify); err != nil || reached {
		t.Fatalf("the box may change the folder it runs from: %v %v", reached, err)
	}
	if reached, err := sandbox.Reaches(f.other, s.SID(), sandbox.ReadExecute); err != nil || !reached {
		t.Fatalf("the box cannot run from its folder: %v %v", reached, err)
	}
}
