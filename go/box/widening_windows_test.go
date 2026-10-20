package box

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"golang.org/x/sys/windows"
)

// capabilitiesChild prints its token's capability SIDs, comma-separated.
func capabilitiesChild() {
	const tokenCapabilities = 30
	tok := windows.GetCurrentProcessToken()
	var n uint32
	_ = windows.GetTokenInformation(tok, tokenCapabilities, nil, 0, &n)
	if n < uint32(unsafe.Sizeof(windows.Tokengroups{})) {
		n = uint32(unsafe.Sizeof(windows.Tokengroups{}))
	}
	buf := make([]byte, n)
	if err := windows.GetTokenInformation(tok, tokenCapabilities, &buf[0], n, &n); err != nil {
		fmt.Println("unreadable")
		return
	}
	var sids []string
	for _, g := range (*windows.Tokengroups)(unsafe.Pointer(&buf[0])).AllGroups() {
		sids = append(sids, g.Sid.String())
	}
	fmt.Println("capabilities=" + strings.Join(sids, ","))
}

// TestWideningsAreDeclaredWithAReason: a widening is one of the two kinds,
// names its upstream reason and is declared once; a box whose declaration
// carries no write-attributes widening is refused write-attributes folders
// before anything changes (ruling 49 item 1).
func TestWideningsAreDeclaredWithAReason(t *testing.T) {
	for name, w := range map[string][]Widening{
		"unknown":   {{Kind: "network", Reason: "x"}},
		"no reason": {{Kind: AncestorAttributes, Reason: " "}},
		"twice":     {{Kind: WriteAttributes, Reason: "a"}, {Kind: WriteAttributes, Reason: "b"}},
	} {
		if err := checkWidenings(w); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := checkWidenings([]Widening{{Kind: AncestorAttributes, Reason: "a"}, {Kind: WriteAttributes, Reason: "b"}}); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	_, err := Open(Options{Root: f.root, App: "box-undeclared", Workspace: f.workspace, Program: filepath.Join(f.bin, "x.exe"),
		ReadExecuteAttributes: []string{f.other}})
	if err == nil || !strings.Contains(err.Error(), WriteAttributes) {
		t.Fatalf("an undeclared write-attributes folder: %v", err)
	}
	if _, err := os.Stat(f.root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the refused box made its root: %v", err)
	}
}

// writeAttributesOn reports whether path's own list gives sid
// FILE_WRITE_ATTRIBUTES.
func writeAttributesOn(t *testing.T, path, sid string) bool {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range strings.Split(sd.String(), "(")[1:] {
		fields := strings.Split(strings.TrimSuffix(entry, ")"), ";")
		if len(fields) < 6 || fields[5] != sid || fields[0] != "A" {
			continue
		}
		var mask uint64
		if _, err := fmt.Sscanf(fields[2], "0x%x", &mask); err == nil && mask&windows.FILE_WRITE_ATTRIBUTES != 0 {
			return true
		}
		if strings.Contains(fields[2], "FA") || strings.Contains(fields[2], "FW") {
			return true
		}
	}
	return false
}

// TestWideningsReachOnlyTheDeclaringBox: a box whose declaration carries
// both widenings starts its processes with its app's capability and has
// write-attributes on its declared run-from folder alone; the program's
// folder keeps read-execute. A box of the same app without the declaration
// carries no capability, and Open refuses it the write-attributes folder
// (ruling 49 item 1, KIT-S7).
func TestWideningsReachOnlyTheDeclaringBox(t *testing.T) {
	f := newFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(f.bin, "boxed-app.exe")
	copyFile(t, self, program)
	capability, err := supervision.AppCapabilitySID("box-widened")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name      string
		widenings []Widening
		modules   []string
		want      string
	}{
		{"declared", []Widening{{Kind: AncestorAttributes, Reason: "upstream issue A"}, {Kind: WriteAttributes, Reason: "upstream issue B"}}, []string{f.other}, capability},
		{"undeclared", nil, nil, ""},
	} {
		s, err := Open(Options{Root: f.root, App: "box-widened", Workspace: f.workspace, Program: program, ReadExecuteAttributes: c.modules, Widenings: c.widenings})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		dropProfile(t, s.Box().Profile)
		if got := writeAttributesOn(t, f.other, s.SID()); got != (c.modules != nil) {
			s.Close()
			t.Fatalf("%s: write-attributes on the declared folder %v", c.name, got)
		}
		if writeAttributesOn(t, f.bin, s.SID()) {
			s.Close()
			t.Fatalf("%s: write-attributes on the program's folder", c.name)
		}
		outR, outW, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		p, err := s.Start(ctx, program, nil, append(Environment(os.Environ(), s.Home()), "OA_BOX_CHILD=capabilities"), "", nil, outW, outW, false)
		outW.Close()
		if err != nil {
			cancel()
			s.Close()
			t.Fatalf("%s: %v", c.name, err)
		}
		var out strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := outR.Read(buf)
			out.WriteString(string(buf[:n]))
			if err != nil {
				break
			}
		}
		outR.Close()
		code, werr := p.Wait()
		cancel()
		if _, err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if werr != nil || code != 0 {
			t.Fatalf("%s: exit %d %v (%s)", c.name, code, werr, out.String())
		}
		if got := strings.TrimSpace(out.String()); got != "capabilities="+c.want {
			t.Fatalf("%s: the boxed child reported %q", c.name, got)
		}
		if writeAttributesOn(t, f.other, s.SID()) {
			t.Fatalf("%s: write-attributes outlived the session", c.name)
		}
	}
}

// TestARequestedFolderInTheProfileDataIsRefused: a folder an app asks for
// is refused in an AppData folder and in a dot folder of the home, and
// admitted in a temporary folder; a folder the person picks is kept as
// picked (ruling 49 item 1).
func TestARequestedFolderInTheProfileDataIsRefused(t *testing.T) {
	roaming, err := layout.AccountRoamingAppData()
	if err != nil {
		t.Fatal(err)
	}
	home, err := layout.AccountHome()
	if err != nil {
		t.Fatal(err)
	}
	local, err := layout.AccountLocalAppData()
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{roaming, filepath.Dir(roaming), filepath.Join(home, ".oa-box-test-settings", "x"), filepath.Join(local, "Temp")} {
		if err := checkRequested(folder); !errors.Is(err, ErrWorkspace) {
			t.Errorf("%s: %v", folder, err)
		}
	}
	f := newFixture(t)
	if err := checkRequested(f.other); err != nil {
		t.Fatalf("a folder outside the profile data: %v", err)
	}
	b, err := Locate(f.root, "box-picked", f.workspace)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := grantFolder(b, nil, f.other, sandbox.ReadExecute, false, true, ""); err != nil {
		t.Fatal(err)
	}
	if err := grantFolder(b, nil, f.other, sandbox.Modify, false, false, ""); err != nil {
		t.Fatal(err)
	}
	rec, why := readRecord(b)
	if why != "" || len(rec.Grants) != 1 || !rec.Grants[0].Picked || rec.Grants[0].Access != sandbox.Modify {
		t.Fatalf("kept %+v (%s)", rec.Grants, why)
	}
}

// TestARequestedFolderHoldingAMovedDataFolderIsRefused: with a data folder
// the person moved to <base>\Data\Roaming, a request for <base>\Data, whose
// tree holds it, is refused, and a request for <base>\Data\Projects beside
// it is admitted (ruling 2026-11-26 item 2). The base lies outside the
// profile's application data once, and below a recorded Temp folder once,
// where a folder is admitted only when it holds no data folder.
func TestARequestedFolderHoldingAMovedDataFolderIsRefused(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	outside, err := os.MkdirTemp(wd, "widening-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(outside) })
	local, err := layout.AccountLocalAppData()
	if err != nil {
		t.Fatal(err)
	}
	belowTemp, err := os.MkdirTemp(filepath.Join(local, "Temp"), "oa-widening-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(belowTemp) })
	home, err := layout.AccountHome()
	if err != nil {
		t.Fatal(err)
	}
	data, temps, err := profileDataFolders(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range append(data, temps...) {
		if lexicallyOverlaps(strings.ToLower(filepath.Clean(p)), strings.ToLower(outside)) {
			t.Fatalf("the test's own folder %s is not outside the profile data: %s", outside, p)
		}
	}
	recorded := accountDataFolders
	t.Cleanup(func() { accountDataFolders = recorded })
	for _, base := range []string{outside, belowTemp} {
		folder := filepath.Join(base, "Data")
		moved := filepath.Join(folder, "Roaming")
		projects := filepath.Join(folder, "Projects")
		for _, dir := range []string{moved, projects} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		accountDataFolders = func() (roaming, local []string, err error) {
			roaming, local, err = recorded()
			return append(roaming, moved), local, err
		}
		if err := checkRequested(folder); !errors.Is(err, ErrWorkspace) {
			t.Errorf("%s holds the moved data folder: %v", folder, err)
		}
		if err := checkRequested(moved); !errors.Is(err, ErrWorkspace) {
			t.Errorf("%s is the moved data folder: %v", moved, err)
		}
		if err := checkRequested(projects); err != nil {
			t.Errorf("%s beside the moved data folder: %v", projects, err)
		}
	}
}
