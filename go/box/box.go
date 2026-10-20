// Package box runs an application inside its box: one AppContainer per app
// and workspace, named oa.app.<app>.<workspace id>, that the kernel proves
// to every OA service as the rights subject box:<app>/<workspace>
// (identity ID-O1, CONTRACT.md KIT-B1..KIT-B6). It is the generic form of
// the first contained application session (W1-26), for any application.
//
// A session grants the app's program read-execute, the workspace modify and
// every folder the person gave the box before (KIT-B3), starts the program
// in the container (FAC-P3), and adds a folder the person grants while it
// runs with no restart (KIT-S8). Its end restores every access list from the
// kit manifest's snapshots (KIT-S4); a session that crashed is restored the
// same way at the box's next start (KIT-B5). The box's home is the folder
// Windows keeps for its profile, which it reaches with no grant.
package box

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	cas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/recordfile"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// The refusals.
var (
	// ErrRunning: a session of this box is already running.
	ErrRunning = errors.New("box: a session of this box is already running")
	// ErrWorkspace: the folder cannot be a box's workspace or grant.
	ErrWorkspace = errors.New("box: the folder cannot be given to a box")
	// ErrTooManyBoxes: the runtime admits as many boxes as its endpoints
	// hold, and this box is not among them (KIT-B7). Removing boxes no
	// longer used frees room.
	ErrTooManyBoxes = errors.New("box: this box cannot reach OA's services because too many boxes exist; remove boxes you no longer use")
)

// A Widening is one access a box's declaration asks beyond the narrow
// grant every box gets, because the app's upstream runtime needs it (ruling
// 49 item 1). Kind is AncestorAttributes or WriteAttributes; Reason names
// the upstream issue. Only an adopter's signed declaration carries
// widenings: an app boxed by the person's action gets none (box state
// ruling 2026-11-23).
type Widening struct {
	Kind   string `json:"kind"`
	Reason string `json:"reason"`
}

const (
	// AncestorAttributes: the app resolves its folder by reading the
	// attributes of every folder above it. Its box carries the app's
	// capability (sandbox.AppCapabilitySID), which the per-machine install
	// names on the system drive's root and the profiles folder (KIT-S7).
	AncestorAttributes = "ancestor-attributes"
	// WriteAttributes: the app opens the files it runs from with
	// FILE_WRITE_ATTRIBUTES. Its box grants sandbox.ReadExecuteAttributes on
	// the run-from folders Options.ReadExecuteAttributes names.
	WriteAttributes = "write-attributes"
)

// checkWidenings refuses an unknown kind, a widening without a reason and
// a kind named twice.
func checkWidenings(widenings []Widening) error {
	seen := map[string]bool{}
	for _, w := range widenings {
		if w.Kind != AncestorAttributes && w.Kind != WriteAttributes {
			return fmt.Errorf("box: %q is no widening", w.Kind)
		}
		if strings.TrimSpace(w.Reason) == "" {
			return fmt.Errorf("box: the widening %s names no upstream reason", w.Kind)
		}
		if seen[w.Kind] {
			return fmt.Errorf("box: the widening %s is declared twice", w.Kind)
		}
		seen[w.Kind] = true
	}
	return nil
}

// widened reports whether widenings carry kind.
func widened(widenings []Widening, kind string) bool {
	return slices.ContainsFunc(widenings, func(w Widening) bool { return w.Kind == kind })
}

// Box names one box: an app in one workspace.
type Box struct {
	// App is the application, lower-case letters, digits and hyphens.
	App string
	// Workspace is the folder the box was started in, as first given.
	Workspace string
	// WorkspaceID is the 16-digit id of the workspace folder's file identity:
	// the same folder is the same box after a rename.
	WorkspaceID string
	// Profile is the AppContainer profile, oa.app.<app>.<workspace id>.
	Profile string
	// Subject is the rights subject program, box:<app>/<workspace id>.
	Subject string
	// Dir is the box's state folder under the caller's root: its record,
	// kit manifest and locks. The box never reaches it.
	Dir string
}

// Locate names the box of app in workspace under root, OA's folder for box
// state, with no effect on the machine.
func Locate(root, app, workspace string) (Box, error) {
	if !identity.ValidBoxApp(app) {
		return Box{}, fmt.Errorf("box: %q is not an application name: lower-case letters, digits and hyphens, at most 40", app)
	}
	if !filepath.IsAbs(root) || identity.LocalPath(root) != nil {
		return Box{}, fmt.Errorf("box: the state root %q is not an absolute local path", root)
	}
	folder, err := checkFolder(workspace)
	if err != nil {
		return Box{}, err
	}
	key, err := identity.FileKey(folder)
	if err != nil {
		return Box{}, err
	}
	digest := sha256.Sum256([]byte("oa.box.workspace\x00" + key))
	id := hex.EncodeToString(digest[:8])
	profile, ok := identity.BoxProfile(app, id)
	if !ok {
		return Box{}, fmt.Errorf("box: no profile name for %s in %s", app, folder)
	}
	return Box{App: app, Workspace: folder, WorkspaceID: id, Profile: profile, Subject: identity.BoxSubjectPrefix + app + "/" + id,
		Dir: filepath.Join(filepath.Clean(root), app, id)}, nil
}

// checkFolder is the canonical spelling of an existing local folder that is
// no link.
func checkFolder(folder string) (string, error) {
	if !filepath.IsAbs(folder) || identity.LocalPath(folder) != nil {
		return "", fmt.Errorf("%w: %q is not an absolute local path", ErrWorkspace, folder)
	}
	folder = identity.CanonicalProgramPath(filepath.Clean(folder))
	info, err := os.Lstat(folder)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: %s is not a plain folder", ErrWorkspace, folder)
	}
	return folder, nil
}

// checkGrantable refuses a folder a box may not be given (KIT-B2): a drive
// root, the person's home folder, any folder that holds, is or lies in a
// protected path (OA's own state, the person's key and credential folders,
// browser profiles), and, for a grant that changes files, any folder in a
// system program folder (Windows, Program Files, ProgramData, the account's
// own Programs folder). A box given one of those could reach every project,
// the person's keys, the records that bound it, or programs that run
// outside it. Every folder comes from what the operating system records
// (layout.AccountHome and its peers): the program that starts OA sets its
// environment, and a forged USERPROFILE or LOCALAPPDATA must not move a
// boundary. A recorded folder that cannot be read refuses the grant.
func checkGrantable(folder string, protected []string, modify bool) error {
	if filepath.Dir(folder) == folder {
		return fmt.Errorf("%w: %s is a drive root", ErrWorkspace, folder)
	}
	home, err := layout.AccountHome()
	if err != nil {
		return fmt.Errorf("%w: your home folder cannot be read: %v", ErrWorkspace, err)
	}
	if same, err := identity.SameFile(home, folder); err == nil && same || lexicallyWithin(home, folder) && lexicallyWithin(folder, home) {
		return fmt.Errorf("%w: %s is your home folder; choose a project folder", ErrWorkspace, folder)
	}
	secrets, err := secretFolders(home)
	if err != nil {
		return fmt.Errorf("%w: the folders that hold your keys cannot be read: %v", ErrWorkspace, err)
	}
	for _, p := range append(slices.Clone(protected), secrets...) {
		overlaps, err := overlap(p, folder, true)
		if err != nil {
			return err
		}
		if overlaps {
			return fmt.Errorf("%w: %s overlaps %s, which a box must not reach", ErrWorkspace, folder, p)
		}
	}
	if modify {
		// A folder on the program search path runs what the box writes there
		// outside the box: a changing grant may neither be one nor hold one.
		search, err := searchPath()
		if err != nil {
			return fmt.Errorf("%w: the program search path cannot be read: %v", ErrWorkspace, err)
		}
		for _, p := range search {
			held := lexicallyWithin(p, folder)
			if _, err := os.Stat(p); err == nil {
				// An entry whose identity cannot be read keeps the spelling's
				// answer.
				if same, err := identity.SameFile(p, folder); err == nil {
					held = same
					if inside, err := identity.Within(p, folder); err == nil && !held {
						held = inside
					}
				}
			}
			if held {
				return fmt.Errorf("%w: %s holds %s, a folder on the program search path; a box may only read it (an activated virtual environment puts its own folder there: deactivate it first)", ErrWorkspace, folder, p)
			}
		}
		programs, err := programFolders()
		if err != nil {
			return fmt.Errorf("%w: the system's program folders cannot be read: %v", ErrWorkspace, err)
		}
		for _, p := range programs {
			inside, err := overlap(p, folder, false)
			if err != nil {
				return err
			}
			if inside {
				return fmt.Errorf("%w: %s lies in %s, whose programs run outside the box; a box may only read it", ErrWorkspace, folder, p)
			}
		}
		// Windows runs the Startup folder's programs at sign-in, and the Start
		// menu's shortcuts start what the person opens there, outside the box:
		// a changing grant may neither be, hold nor lie in the Start menu.
		starts, err := startMenuFolders()
		if err != nil {
			return fmt.Errorf("%w: the Start menu folders cannot be read: %v", ErrWorkspace, err)
		}
		for _, p := range starts {
			overlaps, err := overlap(p, folder, true)
			if err != nil {
				return err
			}
			if overlaps {
				return fmt.Errorf("%w: %s overlaps %s, whose programs run outside the box at sign-in or from the Start menu; a box may only read it", ErrWorkspace, folder, p)
			}
		}
		// PowerShell runs the profile scripts in these folders as the person
		// at every start, outside the box (box files ruling 2026-11-23).
		profiles, err := shellProfileFolders()
		if err != nil {
			return fmt.Errorf("%w: the PowerShell profile folders cannot be read: %v", ErrWorkspace, err)
		}
		for _, p := range profiles {
			overlaps, err := overlap(p, folder, true)
			if err != nil {
				return err
			}
			if !overlaps {
				overlaps = holdsExistingAncestor(p, folder)
			}
			if overlaps {
				return fmt.Errorf("%w: %s overlaps %s, whose profile scripts PowerShell runs outside the box at every start; a box may only read it", ErrWorkspace, folder, p)
			}
		}
	}
	return nil
}

// checkRequested refuses, for a folder an app asked for and the person
// allowed, a folder that is or lies in the profile's application data: an
// AppData folder (Roaming, Local, LocalLow, or a data folder the person
// moved) or a folder of the home whose name starts with a dot, and a folder
// that holds one, such as the folder above a moved Roaming folder (ruling
// 2026-11-26 item 2). Apps keep their settings, keys and caches there, and
// a box receives a folder there only when the person picked it
// (GrantFolder) or it is the app's own run folder (ruling 49 item 1). The
// Temp folder of each recorded local data folder, where programs leave work
// for the person, stays admitted for a folder below it that holds no data
// folder. The secret folder list (checkGrantable) is the second check.
func checkRequested(folder string) error {
	home, err := layout.AccountHome()
	if err != nil {
		return fmt.Errorf("%w: your home folder cannot be read: %v", ErrWorkspace, err)
	}
	data, temps, err := profileDataFolders(home)
	if err != nil {
		return fmt.Errorf("%w: your application data folders cannot be read: %v", ErrWorkspace, err)
	}
	if child, ok := homeChild(folder, home); ok && strings.HasPrefix(child, ".") {
		return fmt.Errorf("%w: %s is a settings folder of your home; give it to the box yourself if it should have it", ErrWorkspace, folder)
	}
	belowTemp := false
	for _, temp := range temps {
		if _, err := os.Stat(temp); err != nil {
			continue
		}
		// A folder below Temp; Temp itself is the profile's.
		inside, err := identity.Within(folder, temp)
		if err != nil {
			return err
		}
		if inside {
			belowTemp = true
			break
		}
	}
	for _, p := range data {
		var touches bool
		if belowTemp {
			// A folder below Temp lies in Local by design.
			touches, err = holds(folder, p)
		} else {
			touches, err = overlap(p, folder, true)
		}
		if err != nil {
			return err
		}
		if touches {
			return fmt.Errorf("%w: %s lies in or holds %s, where apps keep their settings and keys; give it to the box yourself if it should have it", ErrWorkspace, folder, p)
		}
	}
	return nil
}

// accountDataFolders reads the account's recorded data folders for
// profileDataFolders.
var accountDataFolders = dataFolders

// holds reports whether folder is p or holds it, by file identity when p
// exists and by spelling otherwise.
func holds(folder, p string) (bool, error) {
	if p == "" {
		return false, nil
	}
	p = filepath.Clean(p)
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		return lexicallyWithin(p, folder), nil
	} else if err != nil {
		return false, err
	}
	same, err := identity.SameFile(p, folder)
	if err != nil || same {
		return same, err
	}
	return identity.Within(p, folder)
}

// profileDataFolders are the AppData folder above each of the account's
// data folders, each data folder itself (one the person moved lies
// elsewhere) and each folder of home whose name starts with a dot; and the
// Temp folder of each local data folder.
func profileDataFolders(home string) (data, temps []string, err error) {
	roaming, local, err := accountDataFolders()
	if err != nil {
		return nil, nil, err
	}
	for _, f := range append(roaming, local...) {
		data = append(data, f)
		if identity.SamePathName(filepath.Base(filepath.Dir(f)), "AppData") {
			data = append(data, filepath.Dir(f))
		}
	}
	for _, f := range local {
		temps = append(temps, filepath.Join(f, "Temp"))
	}
	// The home's own AppData folder holds LocalLow and stays the profile's
	// when the person moved Roaming and Local elsewhere.
	data = append(data, filepath.Join(home, "AppData"))
	entries, err := os.ReadDir(home)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			data = append(data, filepath.Join(home, e.Name()))
		}
	}
	return data, temps, nil
}

// holdsExistingAncestor reports whether folder is or holds the nearest
// existing folder above a protected path p that does not exist yet, judged by
// file identity: a profile folder PowerShell would create in Documents is
// reached through a junction or a substituted drive under another spelling.
// A drive root and an unreadable identity answer false; the spelling's
// answer stands.
func holdsExistingAncestor(p, folder string) bool {
	if _, err := os.Stat(p); err == nil {
		return false
	}
	ancestor := filepath.Dir(p)
	for {
		if _, err := os.Stat(ancestor); err == nil {
			break
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return false
		}
		ancestor = parent
	}
	if filepath.Dir(ancestor) == ancestor {
		return false
	}
	if same, err := identity.SameFile(ancestor, folder); err == nil && same {
		return true
	}
	inside, err := identity.Within(ancestor, folder)
	return err == nil && inside
}

// overlap reports whether folder is p or lies in it, and with holds also
// whether folder holds p. A path that does not exist yet compares by its
// spelling.
func overlap(p, folder string, holds bool) (bool, error) {
	if p == "" {
		return false, nil
	}
	p = filepath.Clean(p)
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		if holds {
			return lexicallyOverlaps(p, folder), nil
		}
		return lexicallyWithin(folder, p), nil
	} else if err != nil {
		return false, err
	}
	same, err := identity.SameFile(p, folder)
	if err != nil || same {
		return same, err
	}
	inside, err := identity.Within(folder, p)
	if err != nil || inside || !holds {
		return inside, err
	}
	return identity.Within(p, folder)
}

// secretFolders are the person's key, credential and browser profile
// folders under the recorded home and data folders (dataFolders), which no
// box is given (sandboxing design 3.2).
func secretFolders(home string) ([]string, error) {
	var out []string
	for _, rel := range []string{".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".config", ".git-credentials", ".netrc", ".npmrc", ".pypirc",
		".claude", ".claude.json", ".codex", ".cargo", ".huggingface", ".cache"} {
		out = append(out, filepath.Join(home, rel))
	}
	roaming, local, err := dataFolders()
	if err != nil {
		return nil, err
	}
	for _, base := range roaming {
		for _, rel := range []string{`Microsoft\Credentials`, `Microsoft\Protect`, `Microsoft\Crypto`, `Microsoft\SystemCertificates`,
			`Mozilla\Firefox`, `Opera Software`, `gcloud`, `GitHub CLI`, `1Password`, `Bitwarden`, `KeePass`} {
			out = append(out, filepath.Join(base, rel))
		}
	}
	for _, base := range local {
		for _, rel := range []string{`Microsoft\Credentials`, `Microsoft\Vault`, `Google\Chrome\User Data`, `Microsoft\Edge\User Data`,
			`BraveSoftware`, `Chromium\User Data`, `Vivaldi\User Data`, `Packages`, `Microsoft\TokenBroker`, `1Password`, `Bitwarden`} {
			out = append(out, filepath.Join(base, rel))
		}
	}
	return out, nil
}

// searchPath is every absolute folder on the program search path: the
// environment's PATH, which the box's own programs search, and the search
// path the operating system records for this account's new processes
// (layout.AccountSearchPath), which a forged PATH cannot hide.
func searchPath() ([]string, error) {
	var out []string
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if filepath.IsAbs(p) {
			out = append(out, filepath.Clean(p))
		}
	}
	recorded, err := recordedSearchPath()
	if err != nil {
		return nil, err
	}
	return append(out, recorded...), nil
}

// lexicallyWithin reports whether a is b or lies in it, by their spelling,
// comparing names as identity compares path names.
func lexicallyWithin(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	return identity.SamePathName(a, b) || identity.PathNameWithin(a, b)
}

// homeChild returns the first name below home on the way to folder, when
// folder lies below home.
func homeChild(folder, home string) (string, bool) {
	if !identity.PathNameWithin(folder, home) {
		return "", false
	}
	separator := func(r rune) bool { return r == '/' || r == '\\' }
	return strings.FieldsFunc(folder, separator)[len(strings.FieldsFunc(home, separator))], true
}

// lexicallyOverlaps reports whether a and b are one path or one lies in the
// other, by their spelling, comparing names as identity does.
func lexicallyOverlaps(a, b string) bool {
	return lexicallyWithin(a, b) || lexicallyWithin(b, a)
}

// A kept grant is one folder the person gave a box, kept until removed
// (ruling O4): its path, the file identity the person approved, the access,
// and whether the person picked it (GrantFolder) rather than allowed an
// app's request (Session.Grant). A grant without Picked is judged as a
// request again at each start (checkRequested).
type kept struct {
	Path   string         `json:"path"`
	ID     string         `json:"id"`
	Access sandbox.Access `json:"access"`
	Picked bool           `json:"picked,omitempty"`
}

// record is the box's own state, box.json beside its manifest.
type record struct {
	Format      int    `json:"format"`
	App         string `json:"app"`
	Workspace   string `json:"workspace"`
	WorkspaceID string `json:"workspace_id"`
	Grants      []kept `json:"grants"`
	// RunFrom names the folders the box's latest start runs from: the
	// program's folder, ReadExecute and ReadExecuteAttributes. No folder the
	// app asks for may change them (step 10b ruling S1).
	RunFrom []string `json:"run_from,omitempty"`
}

const recordFormat = 1

func recordPath(b Box) string   { return filepath.Join(b.Dir, "box.json") }
func manifestPath(b Box) string { return filepath.Join(b.Dir, "sandbox.json") }
func sessionLock(b Box) string  { return filepath.Join(b.Dir, "session.lock") }

// openBoxRecord lets the box's CAS writer replace the record while a reader
// still holds the previous file.
func openBoxRecord(path string) (*os.File, error) {
	return recordfile.Open(path)
}

func readBoxRecord(path string) ([]byte, error) {
	f, err := openBoxRecord(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// readRecord reads the box's record; an absent or unreadable one is a new
// box's, since the record holds no authority the person cannot give again.
func readRecord(b Box) (record, string) {
	fresh := record{Format: recordFormat, App: b.App, Workspace: b.Workspace, WorkspaceID: b.WorkspaceID}
	data, err := readBoxRecord(recordPath(b))
	if errors.Is(err, os.ErrNotExist) {
		return fresh, ""
	}
	if err != nil {
		return fresh, "the box record could not be read (" + err.Error() + "); its kept folders are not granted"
	}
	var r record
	if err := json.Unmarshal(data, &r); err != nil || r.Format != recordFormat || r.App != b.App || r.WorkspaceID != b.WorkspaceID {
		return fresh, "the box record is not this box's; its kept folders are not granted"
	}
	r.Workspace = b.Workspace
	return r, ""
}

// ensureRecord writes the box's record when it has none, or when the one
// there is not this box's: its app, workspace and no kept folders.
func ensureRecord(b Box) error {
	return cas.Change(recordPath(b), func(cur []byte) ([]byte, error) {
		if len(cur) > 0 {
			var old record
			if err := json.Unmarshal(cur, &old); err == nil && old.Format == recordFormat && old.App == b.App && old.WorkspaceID == b.WorkspaceID {
				return cur, nil
			}
		}
		raw, err := json.MarshalIndent(record{Format: recordFormat, App: b.App, Workspace: b.Workspace, WorkspaceID: b.WorkspaceID, Grants: []kept{}}, "", "  ")
		return append(raw, '\n'), err
	})
}

// keep adds a folder to the box's kept grants, widening one already kept.
func keep(b Box, g kept) error {
	return cas.Change(recordPath(b), func(cur []byte) ([]byte, error) {
		r := record{Format: recordFormat, App: b.App, Workspace: b.Workspace, WorkspaceID: b.WorkspaceID}
		if len(cur) > 0 {
			var old record
			if err := json.Unmarshal(cur, &old); err == nil && old.Format == recordFormat && old.App == b.App && old.WorkspaceID == b.WorkspaceID {
				r.Grants, r.RunFrom = old.Grants, old.RunFrom
			}
		}
		found := false
		for i := range r.Grants {
			if r.Grants[i].ID == g.ID {
				found = true
				r.Grants[i].Path = g.Path
				if g.Access == sandbox.Modify {
					r.Grants[i].Access = sandbox.Modify
				}
				r.Grants[i].Picked = r.Grants[i].Picked || g.Picked
			}
		}
		if !found {
			r.Grants = append(r.Grants, g)
		}
		raw, err := json.MarshalIndent(r, "", "  ")
		return append(raw, '\n'), err
	})
}

// recordRunFrom keeps folders as the folders the box's start runs from,
// beside its kept grants.
func recordRunFrom(b Box, folders []string) error {
	return cas.Change(recordPath(b), func(cur []byte) ([]byte, error) {
		r := record{Format: recordFormat, App: b.App, Workspace: b.Workspace, WorkspaceID: b.WorkspaceID, Grants: []kept{}}
		if len(cur) > 0 {
			var old record
			if err := json.Unmarshal(cur, &old); err == nil && old.Format == recordFormat && old.App == b.App && old.WorkspaceID == b.WorkspaceID {
				r = old
			}
		}
		r.RunFrom = slices.Clone(folders)
		raw, err := json.MarshalIndent(r, "", "  ")
		return append(raw, '\n'), err
	})
}

// requestedProtected is protected with the folders the box's latest start
// runs from, for a folder the app asks to change. A record that cannot be
// read refuses: its run-from folders are unknown.
func requestedProtected(b Box, protected []string) ([]string, error) {
	r, why := readRecord(b)
	if why != "" {
		return nil, fmt.Errorf("%w: %s", ErrWorkspace, why)
	}
	return append(slices.Clone(protected), r.RunFrom...), nil
}

// CheckLaunchFile refuses a file a launcher reads to start the box of app in
// workspace when a box could have written it: a file inside root, the
// AppContainer homes, or the workspace or a kept folder of any box whose
// record lies under root. Another box writing the file would take this
// box's folders. With secrets it also refuses a file that is, holds or lies
// in one of the person's key folders (step 10b ruling S2). This box's record
// that cannot be read refuses the file; another box's is left out, since its
// next start keeps none of its folders.
func CheckLaunchFile(root, app, workspace, file string, secrets bool) error {
	b, err := Locate(root, app, workspace)
	if err != nil {
		return err
	}
	r, why := readRecord(b)
	if why != "" {
		return fmt.Errorf("box: %s cannot be judged: %s", file, why)
	}
	places := []string{filepath.Clean(root), b.Workspace}
	for _, g := range r.Grants {
		places = append(places, g.Path)
	}
	_, local, err := dataFolders()
	if err != nil {
		return err
	}
	for _, l := range local {
		places = append(places, filepath.Join(l, "Packages"))
	}
	apps, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, a := range apps {
		if !a.IsDir() || !identity.ValidBoxApp(a.Name()) {
			continue
		}
		boxes, _, err := AppBoxes(root, a.Name())
		if err != nil {
			return err
		}
		for _, other := range boxes {
			places = append(places, other.Workspace)
			for _, g := range other.Grants {
				places = append(places, g.Path)
			}
		}
	}
	for _, p := range places {
		if inside, err := overlap(p, file, false); err != nil || inside {
			return errors.Join(fmt.Errorf("box: %s lies in %s, which a box may change", file, p), err)
		}
	}
	if !secrets {
		return nil
	}
	home, err := layout.AccountHome()
	if err != nil {
		return err
	}
	keys, err := secretFolders(home)
	if err != nil {
		return err
	}
	for _, p := range keys {
		if overlaps, err := overlap(p, file, true); err != nil || overlaps {
			return errors.Join(fmt.Errorf("box: %s overlaps %s, which holds your keys", file, p), err)
		}
	}
	return nil
}

// forget drops every kept grant match selects from the box's record and
// returns them. An absent or unreadable record holds none and stays as it
// is.
func forget(b Box, match func(kept) bool) ([]kept, error) {
	unchanged := errors.New("box: the record holds no such folder")
	var removed []kept
	err := cas.Change(recordPath(b), func(cur []byte) ([]byte, error) {
		removed = nil
		var r record
		if len(cur) == 0 || json.Unmarshal(cur, &r) != nil || r.Format != recordFormat || r.App != b.App || r.WorkspaceID != b.WorkspaceID {
			return nil, unchanged
		}
		var left []kept
		for _, g := range r.Grants {
			if match(g) {
				removed = append(removed, g)
			} else {
				left = append(left, g)
			}
		}
		if len(removed) == 0 {
			return nil, unchanged
		}
		r.Grants = left
		raw, err := json.MarshalIndent(r, "", "  ")
		return append(raw, '\n'), err
	})
	if errors.Is(err, unchanged) {
		return nil, nil
	}
	return removed, err
}

// keptName reports whether a box receives the variable upper, named in
// upper case, from its starter's environment (KIT-B4): the system's own
// folders and machine facts, the program search path, and the terminal and
// locale. Every other variable, a credential or a path into the person's
// own folders among them, stays outside the box.
func keptName(upper string) bool {
	switch upper {
	case "SYSTEMROOT", "WINDIR", "SYSTEMDRIVE", "COMSPEC", "PATH", "PATHEXT",
		"PROGRAMFILES", "PROGRAMFILES(X86)", "PROGRAMW6432", "COMMONPROGRAMFILES", "COMMONPROGRAMFILES(X86)",
		"COMMONPROGRAMW6432", "PROGRAMDATA", "ALLUSERSPROFILE", "PUBLIC", "OS",
		"NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE", "PROCESSOR_IDENTIFIER", "PROCESSOR_LEVEL",
		"PROCESSOR_REVISION", "TERM", "COLORTERM", "WT_SESSION", "WT_PROFILE_ID", "LANG", "LANGUAGE", "TZ":
		return true
	}
	return strings.HasPrefix(upper, "LC_")
}

// Environment is the box's environment: the variables of base that
// keptName keeps or extra names, and the box's own home folders: HOME and
// USERPROFILE, APPDATA, LOCALAPPDATA, TEMP and TMP, each under home.
// extra names variables an application's registration needs; a caller
// passes none that carries a credential.
func Environment(base []string, home string, extra ...string) []string {
	var out []string
	for _, kv := range base {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			continue
		}
		upper := strings.ToUpper(name)
		kept := keptName(upper)
		for _, e := range extra {
			kept = kept || strings.EqualFold(e, name)
		}
		if kept {
			out = append(out, kv)
		}
	}
	return append(out, "HOME="+filepath.Join(home, "home"), "USERPROFILE="+filepath.Join(home, "home"),
		"APPDATA="+filepath.Join(home, "roaming"), "LOCALAPPDATA="+filepath.Join(home, "local"),
		"TEMP="+filepath.Join(home, "temp"), "TMP="+filepath.Join(home, "temp"))
}

// homeFolders are the folders Environment names under a box's home.
var homeFolders = []string{"home", "roaming", "local", "temp"}

// Workspaces reads the workspace path each box's record under root holds,
// keyed by the box's subject, box:<app>/<workspace id> (KIT-B7). OA writes
// the record and the box is never given it, so nothing the box sends names
// its workspace. A box whose record is absent, unreadable or another box's
// is listed in unreadable and absent from the map.
func Workspaces(root string) (workspaces map[string]string, unreadable []string, err error) {
	apps, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	workspaces = map[string]string{}
	for _, app := range apps {
		if !app.IsDir() || !identity.ValidBoxApp(app.Name()) {
			continue
		}
		boxes, err := os.ReadDir(filepath.Join(root, app.Name()))
		if err != nil {
			return nil, nil, err
		}
		for _, ws := range boxes {
			if _, ok := identity.BoxProfile(app.Name(), ws.Name()); !ws.IsDir() || !ok {
				continue
			}
			subject := identity.BoxSubjectPrefix + app.Name() + "/" + ws.Name()
			data, err := readBoxRecord(filepath.Join(root, app.Name(), ws.Name(), "box.json"))
			var r record
			if err != nil || json.Unmarshal(data, &r) != nil || r.Format != recordFormat || r.App != app.Name() || r.WorkspaceID != ws.Name() ||
				!filepath.IsAbs(r.Workspace) {
				unreadable = append(unreadable, subject)
				continue
			}
			workspaces[subject] = filepath.Clean(r.Workspace)
		}
	}
	return workspaces, unreadable, nil
}

// WorkspaceNames is the name a person reads for each box's workspace, keyed
// by subject: the last element of the workspace path, with its parent when
// another box of the same app has a workspace of that name (Projects\site).
// workspaces comes from Workspaces.
func WorkspaceNames(workspaces map[string]string) map[string]string {
	app := func(subject string) string {
		a, _, _ := strings.Cut(strings.TrimPrefix(subject, identity.BoxSubjectPrefix), "/")
		return a
	}
	count := map[string]int{}
	for subject, ws := range workspaces {
		count[app(subject)+"\x00"+identity.PathNameKey(filepath.Base(ws))]++
	}
	names := make(map[string]string, len(workspaces))
	for subject, ws := range workspaces {
		name := filepath.Base(ws)
		if count[app(subject)+"\x00"+identity.PathNameKey(name)] > 1 {
			if parent := filepath.Base(filepath.Dir(ws)); parent != "" && parent != filepath.Dir(ws) {
				name = parent + string(filepath.Separator) + name
			}
		}
		names[subject] = name
	}
	return names
}

// KeptGrant is one folder a box keeps for its later runs (ruling O4): its
// path, whether the box may only read and run there, and whether the person
// picked it (GrantFolder).
type KeptGrant struct {
	Path   string
	Read   bool
	Picked bool
}

// AppBox is one box of an app: the workspace OA's record names and the
// folders it keeps.
type AppBox struct {
	Workspace string
	Grants    []KeptGrant
}

// AppBoxes reads each box of app under root from OA's own records, in
// workspace order. A box whose record is absent, unreadable or another box's
// is left out and counted in skipped. An app with no box reads none.
func AppBoxes(root, app string) (boxes []AppBox, skipped int, err error) {
	if !identity.ValidBoxApp(app) {
		return nil, 0, fmt.Errorf("box: %q is not an application name", app)
	}
	entries, err := os.ReadDir(filepath.Join(root, app))
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	for _, ws := range entries {
		if _, ok := identity.BoxProfile(app, ws.Name()); !ws.IsDir() || !ok {
			continue
		}
		data, err := readBoxRecord(filepath.Join(root, app, ws.Name(), "box.json"))
		var r record
		if err != nil || json.Unmarshal(data, &r) != nil || r.Format != recordFormat || r.App != app || r.WorkspaceID != ws.Name() || !filepath.IsAbs(r.Workspace) {
			skipped++
			continue
		}
		b := AppBox{Workspace: filepath.Clean(r.Workspace)}
		for _, g := range r.Grants {
			b.Grants = append(b.Grants, KeptGrant{Path: g.Path, Read: g.Access == sandbox.ReadExecute, Picked: g.Picked})
		}
		boxes = append(boxes, b)
	}
	slices.SortFunc(boxes, func(a, b AppBox) int { return strings.Compare(a.Workspace, b.Workspace) })
	return boxes, skipped, nil
}

// ErrNotAdmitted is a box's start whose context ended while a runtime that
// serves the root had not admitted the box.
var ErrNotAdmitted = errors.New("box: the runtime has not admitted the box")

// ErrAdmissionFailed is a box the runtime recorded as one it could not admit;
// the runtime's log says why.
var ErrAdmissionFailed = errors.New("box: the runtime could not admit the box")

// RuntimeWatch is a box's start's view of the runtime that serves the root's
// state. It returns nil when no runtime runs, or a channel that closes once
// the runtime running at the call has stopped. ctx bounds what the watch
// holds.
type RuntimeWatch func(ctx context.Context) <-chan struct{}
