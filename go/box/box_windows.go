//go:build windows

package box

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"golang.org/x/sys/windows"
)

var (
	kernel32                    = windows.NewLazySystemDLL("kernel32.dll")
	procFlushConsoleInputBuffer = kernel32.NewProc("FlushConsoleInputBuffer")
)

// refuseElevated refuses an elevated account: an elevated session could give
// a box folders whose programs run with administrator rights (KIT-B2).
func refuseElevated() error {
	self, err := identity.Self()
	if err != nil {
		return err
	}
	if self.Elevated {
		return errors.New("box: run boxes from a terminal that is not elevated")
	}
	return nil
}

// ConsoleGuard holds this process's console, its input opened as CONIN$ and
// its output as CONOUT$ whatever the standard handles are, with the modes
// they had before a boxed program shared the console (KIT-B5).
type ConsoleGuard struct {
	in, out         windows.Handle
	inMode, outMode uint32
	outKept         bool
	once            sync.Once
}

// GuardConsole opens the console this process shares with a boxed program
// and records its input and output modes, before the program starts; nil
// when the process has no console. The caller calls Release on every way
// out, after the boxed program has exited.
func GuardConsole() *ConsoleGuard {
	in, err := openConsole("CONIN$")
	if err != nil {
		return nil
	}
	g := &ConsoleGuard{in: in}
	if windows.GetConsoleMode(in, &g.inMode) != nil {
		windows.CloseHandle(in)
		return nil
	}
	if out, err := openConsole("CONOUT$"); err == nil {
		if windows.GetConsoleMode(out, &g.outMode) == nil {
			g.out, g.outKept = out, true
		} else {
			windows.CloseHandle(out)
		}
	}
	return g
}

func openConsole(name string) (windows.Handle, error) {
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(n, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
}

// Release discards the console input queued while the console was shared,
// which holds the console's replies to a boxed program's terminal queries,
// restores the input and output modes the program may have changed, and
// closes the guard's handles (KIT-B5). The caller calls it after the boxed
// program has exited. It acts once; later calls and a nil guard do nothing.
func (g *ConsoleGuard) Release() {
	if g == nil {
		return
	}
	g.once.Do(func() {
		//unchecked: a console that refuses the flush or the mode has nothing more this process can do
		procFlushConsoleInputBuffer.Call(uintptr(g.in))
		//unchecked: as above
		windows.SetConsoleMode(g.in, g.inMode)
		windows.CloseHandle(g.in)
		if g.outKept {
			//unchecked: as above
			windows.SetConsoleMode(g.out, g.outMode)
			windows.CloseHandle(g.out)
		}
	})
}

// removeSettled is sandbox.Remove keeping the profile, retried for up to
// 10 s while a live grant holds the sandbox a moment (KIT-B5) or another
// sandbox's edit holds an access list it shares (ErrBusy, KIT-S7); each
// retry finishes the removal's captured edit.
func removeSettled(manifest string) (*sandbox.Removal, error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		removal, err := sandbox.Remove(manifest, true)
		if !errors.Is(err, sandbox.ErrInUse) && !errors.Is(err, sandbox.ErrBusy) || time.Now().After(deadline) {
			return removal, err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Options is one box session.
type Options struct {
	// Root is OA's folder for box state, private to the account. Each box
	// keeps its record, kit manifest and locks in Root\<app>\<workspace id>.
	Root string
	// App names the application, lower-case letters, digits and hyphens.
	App string
	// Workspace is the folder the app starts in and may change (ruling O3).
	Workspace string
	// Program is the application's executable. Its folder is granted
	// read-execute unless the box already reaches it.
	Program string
	// Keep and Revision are the registration the launcher checked before
	// granting and starting Program. Both are empty for an unbound session.
	Keep, Revision string
	// ReadExecute names more folders the app runs from: its runtime, its
	// venv. Each is granted read-execute unless the box already reaches it.
	ReadExecute []string
	// ReadExecuteAttributes names folders the app runs from whose files it
	// opens with FILE_WRITE_ATTRIBUTES, as Bun 1.3.14 opens every module it
	// imports: each is granted read-execute plus write-attributes unless the
	// box already reaches it so. Open refuses it unless Widenings carries
	// WriteAttributes.
	ReadExecuteAttributes []string
	// Widenings is the app's declared widenings (ruling 49 item 1): only an
	// adopter's signed declaration carries any, and a box the person's
	// action made has none. AncestorAttributes adds the app's capability to
	// every process the session starts.
	Widenings []Widening
	// Protected names paths no grant of this box may hold, be or lie in:
	// OA's state and the runtime's program, beside Root, which is always
	// protected (KIT-B2).
	Protected []string
	// Diagnostics receives one line per thing the person should know:
	// a restored crash, a kept folder that moved, an ancestor not reached.
	Diagnostics io.Writer
}

// Session is one run of a box: the box's lock, its applied grants and the
// kit's launch hold, from Open to Close.
type Session struct {
	box                     Box
	sid                     string
	home                    string
	program, keep, revision string
	// capabilities are the capability SIDs every process of the session
	// carries: the app's, capabilityApp's, when it declares
	// AncestorAttributes.
	capabilities  []string
	capabilityApp string
	protected     []string
	lock          windows.Handle
	launch        *sandbox.Launch
	mu            sync.Mutex
	closed        bool
	console       *ConsoleGuard
	diag          io.Writer
	// jobs are query handles to the jobs Start's programs run in, and
	// releaseMembers withdraws their membership check from identity
	// (jobs_windows.go); both end at Close.
	jobs           []windows.Handle
	jobRoots       []jobRootRecord
	releaseMembers func()
}

func (s *Session) say(format string, args ...any) {
	if s.diag != nil {
		//unchecked: a diagnostic line is advice; the session's state is unaffected
		fmt.Fprintf(s.diag, format+"\n", args...)
	}
}

// openSessionLock opens the box's session lock alone: one session per box.
func openSessionLock(b Box) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(sessionLock(b))
	if err != nil {
		return 0, err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return 0, ErrRunning
	}
	return h, err
}

// ensureRoot creates root private to this account when it is absent. It
// does not judge an existing root: a running box's ancestor Attributes
// entry (KIT-S7) stands on it while that box runs.
func ensureRoot(root string) error {
	if _, err := os.Lstat(root); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
			return err
		}
		if err := privatedir.Make(root); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	} else if err != nil {
		return err
	}
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("box: the state root %s is not a plain folder", root)
	}
	return nil
}

// Open starts a session of the box of o.App in o.Workspace: it takes the
// box's lock (ErrRunning while another session runs), restores what a
// crashed session left (KIT-B5), grants the program, the workspace and every
// kept folder (KIT-B3), and checks the result as a launch (KIT-S3). Start
// runs the program; Close restores every access list.
func Open(o Options) (_ *Session, err error) {
	if (o.Keep == "") != (o.Revision == "") {
		return nil, ErrJobRootUnavailable
	}
	b, err := Locate(o.Root, o.App, o.Workspace)
	if err != nil {
		return nil, err
	}
	if err := checkWidenings(o.Widenings); err != nil {
		return nil, err
	}
	if len(o.ReadExecuteAttributes) > 0 && !widened(o.Widenings, WriteAttributes) {
		return nil, fmt.Errorf("box: %s declares no %s widening; its run-from folders are granted read-execute", o.App, WriteAttributes)
	}
	var capabilities []string
	capabilityApp := ""
	if widened(o.Widenings, AncestorAttributes) {
		capability, err := supervision.AppCapabilitySID(o.App)
		if err != nil {
			return nil, err
		}
		capabilities, capabilityApp = []string{capability}, o.App
	}
	program := identity.CanonicalProgramPath(filepath.Clean(o.Program))
	if !filepath.IsAbs(program) || identity.LocalPath(program) != nil {
		return nil, fmt.Errorf("box: the program %q is not an absolute local path", o.Program)
	}
	if info, err := os.Stat(program); err != nil || info.IsDir() {
		return nil, fmt.Errorf("box: the program %s is not a file: %v", program, err)
	}
	protected := append([]string{filepath.Clean(o.Root)}, o.Protected...)
	if err := checkGrantable(b.Workspace, protected, true); err != nil {
		return nil, err
	}
	if err := refuseElevated(); err != nil {
		return nil, err
	}
	if err := ensureRoot(filepath.Clean(o.Root)); err != nil {
		return nil, err
	}
	// Judged again with the root made: it compares by file identity now.
	if err := checkGrantable(b.Workspace, protected, true); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		return nil, err
	}
	lock, err := openSessionLock(b)
	if err != nil {
		return nil, err
	}
	// A job record a previous session left, a stopped one among them,
	// belongs to no running session.
	if err := os.Remove(jobRecordPath(b)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errors.Join(err, closeSessionLock(lock))
	}
	s := &Session{box: b, protected: protected, lock: lock, diag: o.Diagnostics, capabilities: capabilities, capabilityApp: capabilityApp,
		program: program, keep: o.Keep, revision: o.Revision}
	defer func() {
		if err != nil {
			err = errors.Join(err, closeSessionLock(s.lock))
		}
	}()
	manifest := manifestPath(b)
	if _, err := os.Lstat(manifest); err == nil {
		removal, err := removeSettled(manifest)
		if err != nil {
			return nil, fmt.Errorf("box: restoring the access lists a stopped session of %s left: %w", b.Profile, err)
		}
		s.say("Restored %d access lists a stopped session of this box left.", len(removal.Revoked))
		for _, changed := range removal.Changed {
			s.say("The access list of %s was changed by someone else since the box granted it; it keeps that change.", changed)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	rec, why := readRecord(b)
	if why != "" {
		s.say("%s", why)
	}
	// The record names the workspace from the box's first start, so the
	// runtime can show the box by its folder (ASK-B1).
	if err := ensureRecord(b); err != nil {
		return nil, err
	}
	setup, err := sandbox.Begin(manifest, b.Profile)
	if err != nil {
		return nil, err
	}
	s.sid = setup.SID()
	cleanup := true
	defer func() {
		if cleanup {
			_, removeErr := removeSettled(manifest)
			err = errors.Join(err, removeErr)
		}
	}()
	needs, err := s.grantAll(setup, program, o.ReadExecute, o.ReadExecuteAttributes, rec)
	if err == nil {
		err = setup.Commit()
	}
	setup.Close()
	if err != nil {
		return nil, err
	}
	if s.home, err = sandbox.ProfileFolder(s.sid); err != nil {
		return nil, err
	}
	for _, name := range homeFolders {
		if err := os.MkdirAll(filepath.Join(s.home, name), 0o700); err != nil {
			return nil, err
		}
	}
	if s.launch, err = sandbox.Prepare(manifest, needs); err != nil {
		return nil, err
	}
	cleanup = false
	return s, nil
}

// grantAll applies a session's grants inside one Setup and returns what the
// launch needs.
func (s *Session) grantAll(setup *sandbox.Setup, program string, readExecute, readExecuteAttributes []string, rec record) ([]sandbox.Grant, error) {
	var needs []sandbox.Grant
	type runFolder struct {
		path   string
		access sandbox.Access
	}
	var runFrom []runFolder
	for _, folder := range append([]string{filepath.Dir(program)}, readExecute...) {
		runFrom = append(runFrom, runFolder{folder, sandbox.ReadExecute})
	}
	for _, folder := range readExecuteAttributes {
		runFrom = append(runFrom, runFolder{folder, sandbox.ReadExecuteAttributes})
	}
	var runFolders []string
	for _, run := range runFrom {
		folder, err := checkFolder(run.path)
		if err != nil {
			return nil, err
		}
		if err := checkGrantable(folder, s.protected, false); err != nil {
			return nil, err
		}
		runFolders = append(runFolders, folder)
		reached, err := sandbox.Reaches(folder, s.sid, run.access)
		if err != nil {
			return nil, err
		}
		if reached {
			continue
		}
		id, err := identity.FileKey(folder)
		if err != nil {
			return nil, err
		}
		if err := setup.GrantBound(sandbox.Grant{Path: folder, Access: run.access}, id); err != nil {
			return nil, err
		}
		needs = append(needs, sandbox.Grant{Path: folder, Access: run.access})
	}
	// A folder the app asks to change may not reach what this start runs
	// from (step 10b ruling S1): the record names them for the runtime.
	if err := recordRunFrom(s.box, runFolders); err != nil {
		return nil, err
	}
	workspaceID, err := identity.FileKey(s.box.Workspace)
	if err != nil {
		return nil, err
	}
	if err := setup.GrantBound(sandbox.Grant{Path: s.box.Workspace, Access: sandbox.Modify}, workspaceID); err != nil {
		return nil, err
	}
	needs = append(needs, sandbox.Grant{Path: s.box.Workspace, Access: sandbox.Modify})
	for _, g := range rec.Grants {
		id, err := identity.FileKey(g.Path)
		if err != nil || id != g.ID {
			s.say("The folder %s you gave this box moved or is gone; give it again to use it.", g.Path)
			continue
		}
		if err := checkGrantable(g.Path, s.protected, g.Access != sandbox.ReadExecute); err != nil {
			s.say("The folder %s is not granted: %v", g.Path, err)
			continue
		}
		if !g.Picked {
			if err := checkRequested(g.Path); err != nil {
				s.say("The folder %s is not granted: %v", g.Path, err)
				continue
			}
			if run := overlapsAny(runFolders, g.Path); run != "" {
				s.say("The folder %s is not granted: it overlaps %s, which this box runs from.", g.Path, run)
				continue
			}
		}
		if err := setup.GrantBound(sandbox.Grant{Path: g.Path, Access: g.Access}, g.ID); err != nil {
			return nil, err
		}
		needs = append(needs, sandbox.Grant{Path: g.Path, Access: g.Access})
	}
	ancestors, err := setup.GrantAncestorAttributes(s.capabilities...)
	if err != nil {
		return nil, err
	}
	if len(ancestors.Unreached) > 0 {
		s.say("The box cannot read the attributes of %s; a program that inspects every folder above its own may stop.", strings.Join(ancestors.Unreached, ", "))
	}
	return needs, nil
}

// overlapsAny is the first of folders that folder is, holds or lies in, or
// "" when none is; a folder whose identity cannot be read counts.
func overlapsAny(folders []string, folder string) string {
	for _, p := range folders {
		if overlaps, err := overlap(p, folder, true); err != nil || overlaps {
			return p
		}
	}
	return ""
}

// Box is the session's box.
func (s *Session) Box() Box { return s.box }

// SID is the box's AppContainer SID, which identity reports for every
// process inside it (ID-O1).
func (s *Session) SID() string { return s.sid }

// Home is the folder Windows keeps for the box's profile; Environment
// places the app's home, application data and temporary folders in it.
func (s *Session) Home() string { return s.home }

// Start runs the program inside the box with args, in the workspace unless
// dir names another granted folder, with env, which should come from
// Environment. Every process it starts stays in the box and its job
// (FAC-P3), which forbids breakaway; the job is admitted as the box's before
// the program's first instruction (admitJob, KIT-B8), so OA proves the
// program and every child it starts as the box.
func (s *Session) Start(ctx context.Context, program string, args, env []string, dir string, stdin, stdout, stderr *os.File, console bool) (*supervision.Process, error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil, errors.New("box: the session is closed")
	}
	if dir == "" {
		dir = s.box.Workspace
	}
	if console {
		s.mu.Lock()
		if s.console == nil {
			s.console = GuardConsole()
		}
		s.mu.Unlock()
	}
	return supervision.Start(ctx, supervision.Options{Executable: program, Args: args, Env: env, Dir: dir,
		Stdin: stdin, Stdout: stdout, Stderr: stderr, Container: s.sid, AppCapability: s.capabilityApp, PreferSystemImages: true, InheritConsole: console, ForceTimeout: 5 * time.Second,
		BeforeRun: func(job uintptr) error { return s.admitJob(windows.Handle(job)) }})
}

// Grant gives the running box one more folder, which its processes open at
// once (KIT-S8), and keeps it for the box's later sessions (ruling O4). The
// folder is one the app asked for and the person allowed: a folder in the
// profile's application data is refused (checkRequested). access is
// sandbox.Modify or sandbox.ReadExecute.
func (s *Session) Grant(folder string, access sandbox.Access) error {
	return grantFolder(s.box, s.protected, folder, access, true, false, "")
}

// CheckGrant reports why Grant would refuse folder with access, with no
// effect: nil when Grant would give it (KIT-B2). A caller checks a folder
// before it asks the person about it.
func (s *Session) CheckGrant(folder string, access sandbox.Access) error {
	if access != sandbox.Modify && access != sandbox.ReadExecute {
		return fmt.Errorf("box: a folder is granted modify or read-execute, not %q", access)
	}
	folder, err := checkFolder(folder)
	if err != nil {
		return err
	}
	protected := s.protected
	if access != sandbox.ReadExecute {
		if protected, err = requestedProtected(s.box, protected); err != nil {
			return err
		}
	}
	if err := checkGrantable(folder, protected, access != sandbox.ReadExecute); err != nil {
		return err
	}
	return checkRequested(folder)
}

// GrantFolder gives the box of app in workspace one more folder, as
// Session.Grant does, from another process of the account: the person's own
// command, which picks the folder, so one in the profile's application data
// is admitted when the secret folder list allows it. A running session's processes open it at once; a box not running
// receives it at its next start.
func GrantFolder(root, app, workspace, folder string, access sandbox.Access, protected []string) error {
	b, err := Locate(root, app, workspace)
	if err != nil {
		return err
	}
	if _, err := os.Stat(b.Dir); err != nil {
		return fmt.Errorf("box: %s has never run in %s: %w", app, b.Workspace, err)
	}
	running := false
	if h, err := openSessionLock(b); errors.Is(err, ErrRunning) {
		running = true
	} else if err != nil {
		return err
	} else {
		windows.CloseHandle(h)
	}
	return grantFolder(b, append([]string{filepath.Clean(root)}, protected...), folder, access, running, true, "")
}

// CheckRequestedFolder reports why GrantRequestedFolder would refuse folder
// for the box of app in workspace, with no effect: nil when it would give
// it. The runtime checks a folder a box asks for before it asks the person.
func CheckRequestedFolder(root, app, workspace, folder string, access sandbox.Access, protected []string) error {
	b, err := Locate(root, app, workspace)
	if err != nil {
		return err
	}
	if access != sandbox.Modify && access != sandbox.ReadExecute {
		return fmt.Errorf("box: a folder is granted modify or read-execute, not %q", access)
	}
	folder, err = checkFolder(folder)
	if err != nil {
		return err
	}
	protected = append([]string{filepath.Clean(root)}, protected...)
	if access != sandbox.ReadExecute {
		if protected, err = requestedProtected(b, protected); err != nil {
			return err
		}
	}
	if err := checkGrantable(folder, protected, access != sandbox.ReadExecute); err != nil {
		return err
	}
	return checkRequested(folder)
}

// GrantRequestedFolder gives the box of app in workspace a folder the box
// asked for and the person allowed, as Session.Grant does, from another
// process of the account: the runtime that asked the person. The folder is
// checked as the box's own request (no folder in the profile's application
// data or a settings folder of the home) and must still be the folder whose
// file identity expectedID names. A running session's processes open it at
// once; a box not running receives it at its next start.
func GrantRequestedFolder(root, app, workspace, folder string, access sandbox.Access, protected []string, expectedID string) error {
	if expectedID == "" {
		return errors.New("box: the allowed folder's identity is required")
	}
	b, err := Locate(root, app, workspace)
	if err != nil {
		return err
	}
	if _, err := os.Stat(b.Dir); err != nil {
		return fmt.Errorf("box: %s has never run in %s: %w", app, b.Workspace, err)
	}
	running := false
	if h, err := openSessionLock(b); errors.Is(err, ErrRunning) {
		running = true
	} else if err != nil {
		return err
	} else {
		windows.CloseHandle(h)
	}
	return grantFolder(b, append([]string{filepath.Clean(root)}, protected...), folder, access, running, false, expectedID)
}

// grantFolder keeps and applies one grant. expected, when set, is the file
// identity the folder must still have.
func grantFolder(b Box, protected []string, folder string, access sandbox.Access, live, picked bool, expected string) error {
	if access != sandbox.Modify && access != sandbox.ReadExecute {
		return fmt.Errorf("box: a folder is granted modify or read-execute, not %q", access)
	}
	folder, err := checkFolder(folder)
	if err != nil {
		return err
	}
	if err := checkGrantable(folder, protected, access != sandbox.ReadExecute); err != nil {
		return err
	}
	if !picked {
		if err := checkRequested(folder); err != nil {
			return err
		}
		if access != sandbox.ReadExecute {
			// A folder the app asks to change may not reach what its box
			// runs from (step 10b ruling S1).
			runFrom, err := requestedProtected(b, nil)
			if err != nil {
				return err
			}
			if err := checkGrantable(folder, runFrom, false); err != nil {
				return err
			}
		}
	}
	if err := refuseElevated(); err != nil {
		return err
	}
	id, err := identity.FileKey(folder)
	if err != nil {
		return err
	}
	if expected != "" && id != expected {
		return fmt.Errorf("box: %s changed after it was allowed", folder)
	}
	if err := keep(b, kept{Path: folder, ID: id, Access: access, Picked: picked}); err != nil {
		return err
	}
	if !live {
		return nil
	}
	// A session between its Setup and its launch holds the sandbox alone
	// for a moment; the grant waits for it on the sandbox's lock.
	return sandbox.GrantLive(manifestPath(b), sandbox.Grant{Path: folder, Access: access}, id)
}

// ReleaseConsole discards the console input pending after a boxed program
// shared this process's console, and restores the console's input and output
// modes (KIT-B5). Close calls it; a caller that cannot Close, because the box's job
// did not confirm its end, calls it once the job is stopped.
func (s *Session) ReleaseConsole() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseConsole()
}

func (s *Session) releaseConsole() {
	s.console.Release()
	s.console = nil
}

// Close ends the session: it lets go of the launch hold and restores every
// access list the session changed, keeping the profile and its home
// (KIT-S4). The caller has waited for the program's whole job to end.
func (s *Session) Close() (*sandbox.Removal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, nil
	}
	s.closed = true
	s.releaseConsole()
	jobErr := s.releaseJobs()
	s.launch.Close()
	removal, err := removeSettled(manifestPath(s.box))
	return removal, errors.Join(err, jobErr, closeSessionLock(s.lock))
}

func closeSessionLock(lock windows.Handle) error {
	if err := windows.CloseHandle(lock); err != nil {
		return fmt.Errorf("box: closing the session lock: %w", err)
	}
	return nil
}

// running reports whether a session of the box runs: another process holds
// its session lock.
func running(b Box) (bool, error) {
	h, err := openSessionLock(b)
	if errors.Is(err, ErrRunning) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, closeSessionLock(h)
}

// RemoveFolder ends one folder the person gave the box of app in workspace
// (ruling O4, KIT-B3): the folder leaves the box's record, and its later
// sessions no longer receive it. A running session loses it at once with
// sandbox.RevokeLiveContext, which waits on the sandbox's lock until ctx
// ends: the box's next open of the folder fails, with no restart. When ctx
// ends first, and for a folder the running box cannot lose exactly (one
// that holds or lies in another folder it is given), RemoveFolder stops the
// box's session: every process of its jobs ends, the session starts nothing
// more, and the box's next start runs without the folder. The error names
// the folder and says the box was stopped. A folder the session never
// received is no error. The workspace itself is refused: removing it is
// removing the box (Remove). folder may be gone; it is then matched by its
// spelling.
func RemoveFolder(ctx context.Context, root, app, workspace, folder string) error {
	return removeFolder(ctx, root, app, workspace, folder, nativeSessionStopOps())
}

func removeFolder(ctx context.Context, root, app, workspace, folder string, ops sessionStopOps) error {
	b, err := Locate(root, app, workspace)
	if err != nil {
		return err
	}
	if _, err := os.Stat(b.Dir); err != nil {
		return fmt.Errorf("box: %s has never run in %s: %w", app, b.Workspace, err)
	}
	if !filepath.IsAbs(folder) {
		return fmt.Errorf("box: %q is not an absolute path", folder)
	}
	folder = identity.CanonicalProgramPath(filepath.Clean(folder))
	id, idErr := identity.FileKey(folder)
	if same, err := identity.SameFile(folder, b.Workspace); err == nil && same || lexicallyWithin(folder, b.Workspace) && lexicallyWithin(b.Workspace, folder) {
		return fmt.Errorf("box: %s is the workspace of %s; remove the box itself to stop using it", folder, b.App)
	}
	removed, err := forget(b, func(g kept) bool {
		return idErr == nil && g.ID == id || identity.SamePathName(filepath.Clean(g.Path), folder)
	})
	if err != nil {
		return err
	}
	if len(removed) == 0 {
		return fmt.Errorf("box: %s in %s was never given %s", b.App, filepath.Base(b.Workspace), folder)
	}
	live, err := running(b)
	if err != nil || !live {
		return err
	}
	var kept []string
	var why error
	for _, g := range removed {
		_, err := sandbox.RevokeLiveContext(ctx, manifestPath(b), g.Path, g.ID)
		// A folder the running session never received has nothing to take
		// back: it moved before the session started.
		if err != nil && !errors.Is(err, sandbox.ErrNotGranted) {
			kept, why = append(kept, g.Path), errors.Join(why, err)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	// The removal is a revocation, and it outranks the running session:
	// the session that could not lose the folder by the deadline stops.
	stopErr, closeErr := stopSession(b, ops)
	if stopErr != nil {
		return fmt.Errorf("box: %s in %s no longer receives %s from its next start; the running session could not lose it and could not be stopped: %w",
			b.App, filepath.Base(b.Workspace), strings.Join(kept, ", "), errors.Join(why, stopErr, closeErr))
	}
	return fmt.Errorf("box: %s in %s could not lose %s while it ran, so the box was stopped; its next start runs without it: %w",
		b.App, filepath.Base(b.Workspace), strings.Join(kept, ", "), errors.Join(why, closeErr))
}

// Remove removes the box of app in workspace (box admission ruling
// 2026-11-23 §8 finding 6): it refuses while a session runs (ErrRunning),
// restores every access list a stopped session left from the kit manifest,
// deletes the box's AppContainer profile with its home, and deletes the
// box's folder under root. The runtime drops the box's SID from admission
// once the folder is gone (KIT-B7). A workspace that is gone is found by
// the path its record holds. A restoration that fails keeps the profile and
// the folder, and the error names the path.
func Remove(root, app, workspace string) error {
	b, err := locateRecorded(root, app, workspace)
	if err != nil {
		return err
	}
	lock, err := openSessionLock(b)
	if err != nil {
		return err
	}
	locked := true
	defer func() {
		if locked {
			windows.CloseHandle(lock)
		}
	}()
	manifest := manifestPath(b)
	if _, err := os.Lstat(manifest); err == nil {
		if _, err := removeSettled(manifest); err != nil {
			return fmt.Errorf("box: restoring the access lists %s in %s changed: %w", b.App, filepath.Base(b.Workspace), err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	sid, err := sandbox.ProfileSID(b.Profile)
	if err != nil {
		return err
	}
	if err := sandbox.DeleteProfile(b.Profile); err != nil {
		return err
	}
	if sandbox.ProfileExists(sid) {
		return fmt.Errorf("box: the profile %s is still there after its deletion", b.Profile)
	}
	// Everything but the session lock goes while this process holds it, so
	// no session starts in between.
	entries, err := os.ReadDir(b.Dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if identity.SamePathName(e.Name(), filepath.Base(sessionLock(b))) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(b.Dir, e.Name())); err != nil {
			return err
		}
	}
	windows.CloseHandle(lock)
	locked = false
	if err := os.RemoveAll(b.Dir); err != nil {
		return err
	}
	// The app's folder goes with its last box.
	//unchecked: a folder that still holds another box stays, as it should
	os.Remove(filepath.Dir(b.Dir))
	return nil
}

// locateRecorded is Locate, and for a workspace that is gone, the box of app
// whose record under root holds that workspace path.
func locateRecorded(root, app, workspace string) (Box, error) {
	b, err := Locate(root, app, workspace)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			if _, statErr := os.Stat(b.Dir); statErr != nil {
				return Box{}, fmt.Errorf("box: %s has no box in %s: %w", app, b.Workspace, statErr)
			}
		}
		return b, err
	}
	workspaces, _, listErr := Workspaces(root)
	if listErr != nil {
		return Box{}, errors.Join(err, listErr)
	}
	want := filepath.Clean(workspace)
	for subject, ws := range workspaces {
		a, id, _ := strings.Cut(strings.TrimPrefix(subject, identity.BoxSubjectPrefix), "/")
		if a != app || !identity.SamePathName(ws, want) {
			continue
		}
		profile, ok := identity.BoxProfile(app, id)
		if !ok {
			continue
		}
		return Box{App: app, Workspace: ws, WorkspaceID: id, Profile: profile, Subject: subject, Dir: filepath.Join(filepath.Clean(root), app, id)}, nil
	}
	return Box{}, fmt.Errorf("box: %s has no box in %s: %w", app, workspace, err)
}
