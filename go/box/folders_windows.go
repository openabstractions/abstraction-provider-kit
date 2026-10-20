//go:build windows

package box

import (
	"path/filepath"
	"slices"

	"github.com/openabstractions/abstraction-storage/go/layout"
	"golang.org/x/sys/windows"

	identity "github.com/openabstractions/abstraction-identity"
)

// dataFolders are the account's roaming and local application data folders:
// where Windows keeps them under the recorded profile, and where the
// account's known folders put them when the person moved them. A known
// folder follows a forged USERPROFILE, which only adds a folder here.
func dataFolders() (roaming, local []string, err error) {
	r, err := layout.AccountRoamingAppData()
	if err != nil {
		return nil, nil, err
	}
	l, err := layout.AccountLocalAppData()
	if err != nil {
		return nil, nil, err
	}
	roaming, local = []string{r}, []string{l}
	if knownLocal, knownRoaming, err := layout.WindowsAccountFolders(layout.Current()); err == nil {
		roaming = addFolder(roaming, knownRoaming)
		local = addFolder(local, knownLocal)
	}
	return roaming, local, nil
}

// addFolder appends folder unless list holds its spelling, ignoring case.
func addFolder(list []string, folder string) []string {
	if folder == "" || !filepath.IsAbs(folder) || slices.ContainsFunc(list, func(f string) bool { return identity.SamePathName(f, filepath.Clean(folder)) }) {
		return list
	}
	return append(list, filepath.Clean(folder))
}

// programFolders are the folders whose programs run outside any box, as the
// operating system records them: the Windows folder the kernel reports,
// Program Files, Program Files (x86) and ProgramData, and each local data
// folder's Programs and Microsoft\WindowsApps. A box may read them and never
// change them.
func programFolders() ([]string, error) {
	windowsDir, err := windows.GetSystemWindowsDirectory()
	if err != nil {
		return nil, err
	}
	out := []string{filepath.Clean(windowsDir)}
	programs, err := layout.ProgramFiles()
	if err != nil {
		return nil, err
	}
	out = append(out, programs)
	// A machine with no 32-bit program folder has nothing there to protect.
	if x86, err := layout.ProgramFilesX86(); err == nil {
		out = addFolder(out, x86)
	}
	data, err := layout.ProgramData()
	if err != nil {
		return nil, err
	}
	out = append(out, data)
	_, local, err := dataFolders()
	if err != nil {
		return nil, err
	}
	for _, base := range local {
		out = append(out, filepath.Join(base, "Programs"), filepath.Join(base, "Microsoft", "WindowsApps"))
	}
	return out, nil
}

// startMenuFolders are the account's Start menu folders, Microsoft\Windows\
// Start Menu under each roaming data folder: its Programs\Startup folder
// runs its programs at sign-in, and its shortcuts start the programs the
// person opens there, outside any box. A box may read them and never change
// them.
func startMenuFolders() ([]string, error) {
	roaming, _, err := dataFolders()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, base := range roaming {
		out = addFolder(out, filepath.Join(base, "Microsoft", "Windows", "Start Menu"))
	}
	return out, nil
}

// shellProfileFolders are the folders whose profile scripts PowerShell runs
// as the person at every start: WindowsPowerShell and PowerShell in the
// account's Documents folder, under the recorded profile and where the
// account's known folder puts it when the person moved it. A box may read
// them and never change them.
func shellProfileFolders() ([]string, error) {
	home, err := layout.AccountHome()
	if err != nil {
		return nil, err
	}
	documents := []string{filepath.Join(home, "Documents")}
	if known, err := layout.ResolvePerson(layout.Current(), layout.Documents); err == nil {
		documents = addFolder(documents, known)
	}
	var out []string
	for _, base := range documents {
		out = append(out, filepath.Join(base, "WindowsPowerShell"), filepath.Join(base, "PowerShell"))
	}
	return out, nil
}

// recordedSearchPath is the program search path the operating system
// records for this account's new processes.
func recordedSearchPath() ([]string, error) { return layout.AccountSearchPath() }
