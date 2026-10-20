//go:build windows

package box

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// forgedBoundariesChild names the environment variable that makes this test
// binary answer as the forged-environment child of
// TestBoxBoundariesIgnoreForgedEnvironment.
const forgedBoundariesChild = "OA_TEST_BOX_FORGED_CHILD"

// boundaryCase is one folder the child judges: modify or read, and whether
// the box may be given it.
type boundaryCase struct {
	Folder  string
	Modify  bool
	Allowed bool
}

// TestBoxBoundariesIgnoreForgedEnvironment: a program that starts a box
// chooses its environment. KIT-B2's refusals find the home, key, browser
// and program folders through what Windows records: the profile list, the
// Windows folder the kernel reports, the machine's ProgramFiles and
// ProgramData records and the registry's Path. This test starts the checks
// in a fresh process whose USERPROFILE, HOME, LOCALAPPDATA, APPDATA,
// ProgramFiles, ProgramW6432, ProgramFiles(x86), ProgramData,
// ALLUSERSPROFILE, SystemRoot, windir, SystemDrive and PATH all name a forged
// folder laid out as a profile. The real folders must stay refused, and a
// project in the forged profile, which the old lookups took for the home
// folder, must be given. Every real folder is only read.
func TestBoxBoundariesIgnoreForgedEnvironment(t *testing.T) {
	if os.Getenv(forgedBoundariesChild) != "" {
		t.Skip("the forged-environment child answers in TestForgedBoundariesChild")
	}
	profile, err := windows.KnownFolderPath(windows.FOLDERID_Profile, windows.KF_FLAG_DEFAULT)
	if err != nil {
		t.Fatal(err)
	}
	machinePrograms, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, windows.KF_FLAG_DEFAULT)
	if err != nil {
		t.Fatal(err)
	}
	windowsDir, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		t.Fatal(err)
	}
	local, roaming := filepath.Join(profile, "AppData", "Local"), filepath.Join(profile, "AppData", "Roaming")
	forged := t.TempDir()
	for _, sub := range []string{`AppData\Local\Programs`, `AppData\Roaming`, "bin", "project"} {
		if err := os.MkdirAll(filepath.Join(forged, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cases := []boundaryCase{
		{Folder: profile, Modify: false},
		{Folder: filepath.Join(profile, ".ssh"), Modify: false},
		{Folder: filepath.Join(profile, ".claude"), Modify: false},
		{Folder: filepath.Join(local, `Google\Chrome\User Data\Default`), Modify: false},
		{Folder: filepath.Join(local, "Packages"), Modify: false},
		{Folder: filepath.Join(roaming, `Microsoft\Credentials`), Modify: false},
		{Folder: filepath.Join(windowsDir, "System32"), Modify: true},
		{Folder: filepath.Join(windowsDir, "System32"), Modify: false, Allowed: true},
		{Folder: filepath.Join(machinePrograms, "oa-forged-test"), Modify: true},
		{Folder: filepath.Join(filepath.VolumeName(windowsDir)+`\`, "ProgramData", "oa-forged-test"), Modify: true},
		{Folder: filepath.Join(local, "Programs", "oa-forged-test"), Modify: true},
		{Folder: filepath.Join(roaming, `Microsoft\Windows\Start Menu\Programs\Startup`), Modify: true},
		{Folder: filepath.Join(forged, "project"), Modify: true, Allowed: true},
	}
	// Every folder the registry's Path names with no variable is on the
	// program search path a forged PATH must not hide.
	for _, key := range []struct {
		root registry.Key
		path string
	}{{registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`}, {registry.CURRENT_USER, "Environment"}} {
		k, err := registry.OpenKey(key.root, key.path, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		raw, _, err := k.GetStringValue("Path")
		k.Close()
		if err != nil {
			continue
		}
		for _, entry := range strings.Split(raw, ";") {
			entry = strings.TrimPrefix(strings.TrimSpace(entry), `\\?\`)
			if entry != "" && !strings.Contains(entry, "%") && filepath.IsAbs(entry) && filepath.Dir(filepath.Clean(entry)) != filepath.Clean(entry) {
				cases = append(cases, boundaryCase{Folder: filepath.Clean(entry), Modify: true})
			}
		}
	}
	request, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestForgedBoundariesChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), forgedBoundariesChild+"="+string(request),
		"USERPROFILE="+forged, "HOME="+forged,
		"LOCALAPPDATA="+filepath.Join(forged, "AppData", "Local"), "APPDATA="+filepath.Join(forged, "AppData", "Roaming"),
		"ProgramFiles="+forged, "ProgramW6432="+forged, "ProgramFiles(x86)="+forged, "ProgramData="+forged, "ALLUSERSPROFILE="+forged,
		"SystemRoot="+forged, "windir="+forged, "SystemDrive=Z:", "PATH="+filepath.Join(forged, "bin"))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("forged-environment child: %v\n%s", err, out)
	}
	line := out
	if i := strings.Index(string(out), "["); i >= 0 {
		line = out[i:]
		if j := strings.Index(string(line), "\n"); j >= 0 {
			line = line[:j]
		}
	}
	var answers []string
	if err := json.Unmarshal(line, &answers); err != nil || len(answers) != len(cases) {
		t.Fatalf("forged-environment child answered %q: %v", out, err)
	}
	for i, c := range cases {
		switch {
		case c.Allowed && answers[i] != "":
			t.Errorf("under a forged environment %s (modify %v) was refused: %s", c.Folder, c.Modify, answers[i])
		case !c.Allowed && answers[i] == "":
			t.Errorf("under a forged environment %s (modify %v) was given to a box", c.Folder, c.Modify)
		}
	}
}

// TestForgedBoundariesChild is the forged-environment process of
// TestBoxBoundariesIgnoreForgedEnvironment. It runs the production checks
// and prints one refusal per case ("" when given) as one JSON line.
func TestForgedBoundariesChild(t *testing.T) {
	raw := os.Getenv(forgedBoundariesChild)
	if raw == "" {
		t.Skip("runs only as the child of TestBoxBoundariesIgnoreForgedEnvironment")
	}
	var cases []boundaryCase
	if err := json.Unmarshal([]byte(raw), &cases); err != nil {
		t.Fatal(err)
	}
	answers := make([]string, len(cases))
	for i, c := range cases {
		if err := checkGrantable(c.Folder, nil, c.Modify); err != nil {
			answers[i] = err.Error()
		}
	}
	line, err := json.Marshal(answers)
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout.Write(append(append([]byte{'\n'}, line...), '\n'))
}
