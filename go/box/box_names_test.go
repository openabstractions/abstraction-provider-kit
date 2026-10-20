package box

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Two boxes of one app whose workspaces share a name show their parents; a
// box of another app with that name shows the name alone; a box whose record
// is not its own is unreadable (ASK-B1).
func TestWorkspaceNames(t *testing.T) {
	root := t.TempDir()
	write := func(app, id string, r record) {
		t.Helper()
		dir := filepath.Join(root, app, id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "box.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	base := t.TempDir()
	a, b, c := filepath.Join(base, "Projects", "site"), filepath.Join(base, "Work", "site"), filepath.Join(base, "Other", "site")
	write("opencode", "0123456789abcdef", record{Format: recordFormat, App: "opencode", Workspace: a, WorkspaceID: "0123456789abcdef"})
	write("opencode", "1123456789abcdef", record{Format: recordFormat, App: "opencode", Workspace: b, WorkspaceID: "1123456789abcdef"})
	write("probe", "2123456789abcdef", record{Format: recordFormat, App: "probe", Workspace: c, WorkspaceID: "2123456789abcdef"})
	write("opencode", "3123456789abcdef", record{Format: recordFormat, App: "opencode", Workspace: c, WorkspaceID: "ffffffffffffffff"})
	workspaces, unreadable, err := Workspaces(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(unreadable) != 1 || unreadable[0] != "box:opencode/3123456789abcdef" {
		t.Fatalf("unreadable = %v", unreadable)
	}
	names := WorkspaceNames(workspaces)
	want := map[string]string{"box:opencode/0123456789abcdef": filepath.Join("Projects", "site"), "box:opencode/1123456789abcdef": filepath.Join("Work", "site"),
		"box:probe/2123456789abcdef": "site"}
	if len(names) != len(want) {
		t.Fatalf("names = %v", names)
	}
	for subject, name := range want {
		if names[subject] != name {
			t.Fatalf("names[%s] = %q, want %q", subject, names[subject], name)
		}
	}
}
