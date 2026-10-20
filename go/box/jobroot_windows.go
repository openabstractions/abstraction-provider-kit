//go:build windows

package box

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

type jobRootRecord struct {
	PID      uint32 `json:"pid"`
	Created  int64  `json:"created"`
	Program  string `json:"program,omitempty"`
	Keep     string `json:"keep,omitempty"`
	Revision string `json:"revision,omitempty"`
}

func rootProcessTimes(process windows.Handle) (windows.Filetime, bool) {
	var created, exited, kernel, user windows.Filetime
	state, err := windows.WaitForSingleObject(process, 0)
	if err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		return created, false
	}
	if windows.GetProcessTimes(process, &created, &exited, &kernel, &user) != nil {
		return created, false
	}
	return created, true
}

// initialJobMember runs before supervision resumes the process. In this
// window exactly one member must exist, even if a later job will have children.
func initialJobMember(job windows.Handle, program, keep, revision string) (jobRootRecord, error) {
	var list struct {
		Assigned, Listed uint32
		PID              uintptr
	}
	result, _, _ := procQueryInformationJobObject.Call(uintptr(job), uintptr(windows.JobObjectBasicProcessIdList),
		uintptr(unsafe.Pointer(&list)), unsafe.Sizeof(list), 0)
	if result == 0 || list.Assigned != 1 || list.Listed != 1 || list.PID == 0 || list.PID > uintptr(^uint32(0)) {
		return jobRootRecord{}, ErrJobRootUnavailable
	}
	proc, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(list.PID))
	if err != nil {
		return jobRootRecord{}, err
	}
	defer windows.CloseHandle(proc)
	created, live := rootProcessTimes(proc)
	if !live || !processInJob(proc, job) {
		return jobRootRecord{}, ErrJobRootUnavailable
	}
	root := jobRootRecord{PID: uint32(list.PID), Created: filetime(created)}
	if keep == "" {
		return root, nil
	}
	image, err := processImage(proc)
	if err != nil {
		return jobRootRecord{}, err
	}
	if !sameJobRootProgram(image, program) {
		return jobRootRecord{}, ErrJobRootUnavailable
	}
	root.Program, root.Keep, root.Revision = image, keep, revision
	return root, nil
}

func processImage(process windows.Handle) (string, error) {
	var name [32768]uint16
	n := uint32(len(name))
	if err := windows.QueryFullProcessImageName(process, 0, &name[0], &n); err != nil {
		return "", err
	}
	return windows.UTF16ToString(name[:n]), nil
}

// A file key can also name a hardlink in a different directory. The box's
// granted program directory belongs to the exact launch pathname.
func sameJobRootProgram(a, b string) bool {
	return identity.SamePathName(identity.CanonicalProgramPath(a), identity.CanonicalProgramPath(b)) &&
		identity.SameSubjectProgram(a, b)
}

// WithJobRoot reads the initial suspended member recorded by the live launcher.
// The supplied peer is independently pinned by PID, creation time, and job
// membership. check may hold and verify the root image while both process
// handles and the query-only job handle remain open.
func WithJobRoot(root string, e Entry, peer identity.Process, check func(JobRoot) error) error {
	app, workspace, ok := identity.ParseBoxSubject(e.Subject)
	if !ok || peer.PID <= 0 || peer.Recycled || peer.StartTime.IsZero() || check == nil {
		return ErrJobRootUnavailable
	}
	raw, err := readBoxRecord(filepath.Join(root, app, workspace, "job.json"))
	if err != nil {
		return ErrJobRootUnavailable
	}
	var r jobRecord
	if json.Unmarshal(raw, &r) != nil || r.Format != jobRecordFormat || r.Stopped || r.PID == 0 ||
		len(r.Jobs) == 0 || len(r.Jobs) > maxSessionJobs || len(r.Roots) != len(r.Jobs) {
		return ErrJobRootUnavailable
	}
	launcher, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE|windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, r.PID)
	if err != nil {
		return ErrJobRootUnavailable
	}
	defer windows.CloseHandle(launcher)
	creation, live := rootProcessTimes(launcher)
	if !live || filetime(creation) != r.Created || !trustedLauncher(launcher) {
		return ErrJobRootUnavailable
	}
	bound, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(peer.PID))
	if err != nil {
		return ErrJobRootUnavailable
	}
	defer windows.CloseHandle(bound)
	started, live := rootProcessTimes(bound)
	if !live || !time.Unix(0, started.Nanoseconds()).Equal(peer.StartTime) {
		return ErrJobRootUnavailable
	}
	for i, value := range r.Jobs {
		var job windows.Handle
		if windows.DuplicateHandle(launcher, windows.Handle(value), windows.CurrentProcess(), &job, jobObjectQuery, false, 0) != nil {
			continue
		}
		if !forbidsBreakaway(job) || !processInJob(bound, job) {
			windows.CloseHandle(job)
			continue
		}
		defer windows.CloseHandle(job)
		err := withInitialProcess(launcher, job, bound, r.Roots[i], check)
		if err != nil {
			return err
		}
		// A stop or a replacement record during the image check withdraws
		// the occurrence, even before its old process finishes exiting.
		current, err := readBoxRecord(filepath.Join(root, app, workspace, "job.json"))
		var latest jobRecord
		if err != nil || json.Unmarshal(current, &latest) != nil || latest.Format != jobRecordFormat ||
			latest.Stopped || latest.PID != r.PID || latest.Created != r.Created ||
			i >= len(latest.Jobs) || i >= len(latest.Roots) || latest.Jobs[i] != value || latest.Roots[i] != r.Roots[i] {
			return ErrJobRootUnavailable
		}
		return nil
	}
	return ErrJobRootUnavailable
}

func withInitialProcess(launcher, job, peer windows.Handle, initial jobRootRecord, check func(JobRoot) error) error {
	if initial.PID == 0 || initial.Created == 0 {
		return ErrJobRootUnavailable
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, initial.PID)
	if err != nil {
		return ErrJobRootUnavailable
	}
	defer windows.CloseHandle(process)
	created, live := rootProcessTimes(process)
	if !live || filetime(created) != initial.Created || !processInJob(process, job) {
		return ErrJobRootUnavailable
	}
	program, err := processImage(process)
	if err != nil {
		return ErrJobRootUnavailable
	}
	if initial.Program != "" || initial.Keep != "" || initial.Revision != "" {
		if initial.Program == "" || initial.Keep == "" || initial.Revision == "" || !sameJobRootProgram(initial.Program, program) {
			return ErrJobRootUnavailable
		}
	}
	if err := check(JobRoot{PID: int(initial.PID), Started: time.Unix(0, created.Nanoseconds()), Program: program,
		Keep: initial.Keep, Revision: initial.Revision}); err != nil {
		return err
	}
	_, launcherLive := rootProcessTimes(launcher)
	_, peerLive := rootProcessTimes(peer)
	_, rootLive := rootProcessTimes(process)
	current, err := processImage(process)
	if !launcherLive || !peerLive || !rootLive || err != nil || !strings.EqualFold(current, program) ||
		!processInJob(process, job) || !processInJob(peer, job) {
		return ErrJobRootUnavailable
	}
	return nil
}
