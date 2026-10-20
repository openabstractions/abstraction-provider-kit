//go:build windows

package box

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unsafe"

	cas "github.com/openabstractions/abstraction-cas/go"
	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

// A box peer counts as the box only as a member of the job object the box's
// launch created (architect ruling 40, second addendum; KIT-B8). Start runs
// the box's first process suspended in a job that forbids breakaway, keeps a
// query handle to that job for the session's life and admits it to identity
// (identity.AdmitBoxMembers) before the process runs, so every process of the
// box, each child of the boxed app among them, is proven a member from its
// first call. The runtime, another process, reads the session's job record
// beside the box's record and checks membership against the same job through
// the launching process (JobMembers). A process carrying the box's
// AppContainer SID outside the job gets user-level proof only.

var (
	procIsProcessInJob            = kernel32.NewProc("IsProcessInJob")
	procQueryInformationJobObject = kernel32.NewProc("QueryInformationJobObject")
)

// jobObjectQuery is JOB_OBJECT_QUERY (winnt.h), which x/sys does not name.
const jobObjectQuery = 0x0004

// processInJob is IsProcessInJob: whether process is a member of job, or of a
// job nested in it. An error is no membership.
func processInJob(process, job windows.Handle) bool {
	var in uint32
	r, _, _ := procIsProcessInJob.Call(uintptr(process), uintptr(job), uintptr(unsafe.Pointer(&in)))
	return r != 0 && in != 0
}

// jobRecord is a running session's job.json beside the box's record: the
// launching process, by its pid and creation time, and the values of its
// query handles to the session's jobs. Only the account's own processes
// write under the box root, and a box is never given it (KIT-B1).
type jobRecord struct {
	Format int `json:"format"`
	// PID and Created name the launching process; Created is its creation
	// time in 100-nanosecond intervals since 1601 (FILETIME).
	PID     uint32 `json:"pid"`
	Created int64  `json:"created"`
	// Jobs are the launching process's handle values, each with
	// JOB_OBJECT_QUERY access.
	Jobs []uint64 `json:"jobs"`
	// Roots names each job's initial suspended member at the same index.
	// Older records still prove membership but cannot prove a job root.
	Roots []jobRootRecord `json:"roots,omitempty"`
	// Stopped is set when RemoveFolder stopped the session (KIT-B3): its
	// jobs were terminated, it admits no member, and it starts nothing more.
	Stopped bool `json:"stopped,omitempty"`
}

const jobRecordFormat = 1

// maxSessionJobs bounds one session's jobs: each Start makes one.
const maxSessionJobs = 64

func jobRecordPath(b Box) string { return filepath.Join(b.Dir, "job.json") }

// admitJob keeps job, a query handle Start's process tree runs in, admits the
// session's membership check to identity on its first job, and writes the
// session's job record for the runtime. It runs while the box's first process
// waits suspended (supervision BeforeRun); an error ends that start.
func (s *Session) admitJob(job windows.Handle) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.Join(errors.New("box: the session is closed"), closeJobQuery(job))
	}
	if len(s.jobs) >= maxSessionJobs {
		return errors.Join(errors.New("box: the session started too many programs"), closeJobQuery(job))
	}
	root, err := initialJobMember(job, s.program, s.keep, s.revision)
	if err != nil {
		return errors.Join(err, windows.CloseHandle(job))
	}
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &created, &exited, &kernel, &user); err != nil {
		return errors.Join(err, windows.CloseHandle(job))
	}
	record := jobRecord{Format: jobRecordFormat, PID: windows.GetCurrentProcessId(), Created: filetime(created)}
	for _, h := range s.jobs {
		record.Jobs = append(record.Jobs, uint64(h))
	}
	record.Jobs = append(record.Jobs, uint64(job))
	record.Roots = append(append([]jobRootRecord(nil), s.jobRoots...), root)
	raw, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return errors.Join(err, windows.CloseHandle(job))
	}
	// A session RemoveFolder stopped starts nothing more; the record's
	// change is the one place both meet.
	if err := cas.Change(jobRecordPath(s.box), func(current []byte) ([]byte, error) {
		var was jobRecord
		if len(current) > 0 && json.Unmarshal(current, &was) == nil && was.Stopped {
			return nil, errSessionStopped
		}
		return append(raw, '\n'), nil
	}); err != nil {
		return errors.Join(err, windows.CloseHandle(job))
	}
	s.jobs = append(s.jobs, job)
	s.jobRoots = append(s.jobRoots, root)
	if s.releaseMembers == nil {
		s.releaseMembers = identity.AdmitBoxMembers(s.sid, s.member)
	}
	return nil
}

// errSessionStopped refuses a start in a session RemoveFolder stopped.
var errSessionStopped = errors.New("box: the session was stopped because a folder was taken from it; start the box again")

// stopSession ends every process of the box's running session, which another
// process may have started (KIT-B3). It marks the session's job record
// stopped, so the session admits no member and starts nothing more, then
// terminates each job the record names through a handle duplicated from the
// launching process, and waits up to the box's force time for their
// processes to end. The launching process must pass the checks JobMembers
// makes. A session that started no program has no job to end.
func stopSession(b Box, ops sessionStopOps) (stopErr, closeErr error) {
	var r jobRecord
	if err := cas.Change(jobRecordPath(b), func(current []byte) ([]byte, error) {
		r = jobRecord{}
		if len(current) > 0 {
			//unchecked: an unreadable record names no job; the mark is written over it
			_ = json.Unmarshal(current, &r)
		}
		r.Format, r.Stopped = jobRecordFormat, true
		raw, err := json.MarshalIndent(r, "", "  ")
		return append(raw, '\n'), err
	}); err != nil {
		return err, nil
	}
	if len(r.Jobs) > maxSessionJobs {
		return errors.New("box: the session's job record names too many jobs"), nil
	}
	var members []windows.Handle
	defer func() {
		closeErr = errors.Join(closeErr, closeSessionMembers(members, ops))
	}()
	stopErr, closeErr = terminateSessionJobs(r, b.App+" in "+filepath.Base(b.Workspace), &members, ops)
	deadline := time.Now().Add(stopForceTime)
	for _, h := range members {
		wait := max(time.Until(deadline), 0)
		event, err := ops.waitForProcess(h, uint32(wait.Milliseconds()))
		if err != nil {
			stopErr = errors.Join(stopErr, fmt.Errorf("box: waiting for a process of the stopped session: %w", err))
		} else if event != windows.WAIT_OBJECT_0 {
			stopErr = errors.Join(stopErr, errors.New("box: a process of the stopped session did not end within its force time"))
		}
	}
	return stopErr, closeErr
}

// stopForceTime bounds the wait for a stopped session's processes to end,
// the force time supervision gives a box's start.
const stopForceTime = 5 * time.Second

type sessionStopOps struct {
	stopJob        func(windows.Handle, uintptr) error
	waitForProcess func(windows.Handle, uint32) (uint32, error)
	closeHandle    func(windows.Handle) error
}

func nativeSessionStopOps() sessionStopOps {
	return sessionStopOps{supervision.StopJob, windows.WaitForSingleObject, windows.CloseHandle}
}

func closeSessionMembers(members []windows.Handle, ops sessionStopOps) error {
	var problems error
	for _, h := range members {
		if err := ops.closeHandle(h); err != nil {
			problems = errors.Join(problems, fmt.Errorf("box: closing a session member's process handle: %w", err))
		}
	}
	return problems
}

// jobMembers opens each process of job for waiting; a process that has
// already ended, or whose id a process outside the job took meanwhile, is
// left out.
func jobMembers(job windows.Handle) []windows.Handle {
	const capacity = 256
	data := make([]uintptr, capacity+2)
	r, _, _ := procQueryInformationJobObject.Call(uintptr(job), uintptr(windows.JobObjectBasicProcessIdList),
		uintptr(unsafe.Pointer(&data[0])), uintptr(8+capacity*int(unsafe.Sizeof(uintptr(0)))), 0)
	if r == 0 {
		return nil
	}
	counts := (*[2]uint32)(unsafe.Pointer(&data[0]))
	var out []windows.Handle
	for _, id := range unsafe.Slice((*uintptr)(unsafe.Add(unsafe.Pointer(&data[0]), 8)), int(min(counts[1], capacity))) {
		h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(id))
		if err != nil {
			continue
		}
		if !processInJob(h, job) {
			windows.CloseHandle(h)
			continue
		}
		out = append(out, h)
	}
	return out
}

// member reports whether process is a member of one of the session's jobs.
func (s *Session) member(process windows.Handle) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, job := range s.jobs {
		if processInJob(process, job) {
			return true
		}
	}
	return false
}

// releaseJobs withdraws the session's membership check, removes its job
// record and closes its job handles. Close calls it with s.mu held.
func (s *Session) releaseJobs() error {
	if s.releaseMembers != nil {
		s.releaseMembers()
		s.releaseMembers = nil
	}
	if len(s.jobs) > 0 {
		// The record names no job before it goes, so a removal a reader's
		// open delays leaves nothing JobMembers accepts.
		empty, err := json.Marshal(jobRecord{Format: jobRecordFormat})
		if err == nil {
			//unchecked: a record left naming the jobs names handles this process closes below, or a process that has ended, which JobMembers refuses
			cas.Change(jobRecordPath(s.box), func([]byte) ([]byte, error) { return empty, nil })
		}
		//unchecked: an empty record left behind names no job
		os.Remove(jobRecordPath(s.box))
	}
	var err error
	for _, job := range s.jobs {
		err = errors.Join(err, closeJobQuery(job))
	}
	s.jobs = nil
	return err
}

func closeJobQuery(job windows.Handle) error {
	if err := windows.CloseHandle(job); err != nil {
		return fmt.Errorf("box: closing a job query handle: %w", err)
	}
	return nil
}

func filetime(t windows.Filetime) int64 {
	return int64(t.HighDateTime)<<32 | int64(t.LowDateTime)
}

// JobMembers is the runtime's membership check for the box e under root
// (identity.BoxMembers): whether a process is a member of a job the box's
// running session created. It reads the session's job record each time, opens
// the launching process the record names, requires its creation time, its
// account (this process's own), a token in no AppContainer and at medium
// integrity or above, and asks IsProcessInJob through a query-only duplicate
// of each job handle it names, whose job must forbid breakaway. A record that
// is absent, unreadable or names another process answers false.
func JobMembers(root string, e Entry) identity.BoxMembers {
	app, workspace, ok := identity.ParseBoxSubject(e.Subject)
	dir := filepath.Join(filepath.Clean(root), app, workspace)
	return func(process windows.Handle) bool {
		if !ok {
			return false
		}
		raw, err := readBoxRecord(filepath.Join(dir, "job.json"))
		if err != nil {
			return false
		}
		var r jobRecord
		if json.Unmarshal(raw, &r) != nil || r.Format != jobRecordFormat || r.Stopped || r.PID == 0 || len(r.Jobs) == 0 || len(r.Jobs) > maxSessionJobs {
			return false
		}
		launcher, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, r.PID)
		if err != nil {
			return false
		}
		defer windows.CloseHandle(launcher)
		var created, exited, kernel, user windows.Filetime
		if windows.GetProcessTimes(launcher, &created, &exited, &kernel, &user) != nil || filetime(created) != r.Created || !trustedLauncher(launcher) {
			return false
		}
		for _, value := range r.Jobs {
			var job windows.Handle
			if windows.DuplicateHandle(launcher, windows.Handle(value), windows.CurrentProcess(), &job, jobObjectQuery, false, 0) != nil {
				continue
			}
			in := forbidsBreakaway(job) && processInJob(process, job)
			windows.CloseHandle(job)
			if in {
				return true
			}
		}
		return false
	}
}

// forbidsBreakaway reports whether job lets no member leave it: neither
// JOB_OBJECT_LIMIT_BREAKAWAY_OK nor JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK is
// set. A box's job is made so (supervision, a contained start); any other is
// no box's.
// supervision.forbidsBreakaway (stop_job_windows.go) is its twin, which
// StopJob applies; keep the two alike.
func forbidsBreakaway(job windows.Handle) bool {
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	r, _, _ := procQueryInformationJobObject.Call(uintptr(job), uintptr(windows.JobObjectExtendedLimitInformation),
		uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits), 0)
	if r == 0 {
		return false
	}
	return limits.BasicLimitInformation.LimitFlags&(windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK|windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK) == 0
}

// The token information classes trustedLauncher reads (winnt.h
// TOKEN_INFORMATION_CLASS).
const tokenIsAppContainer = 29

// mediumIntegrityRID is SECURITY_MANDATORY_MEDIUM_RID (winnt.h).
const mediumIntegrityRID = 0x2000

// trustedLauncher reports whether the launching process runs as this
// process's account, in no AppContainer, at medium integrity or above: a
// process a box or a lower-integrity process cannot be or control.
func trustedLauncher(process windows.Handle) bool {
	var token windows.Token
	if windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token) != nil {
		return false
	}
	defer token.Close()
	them, err := token.GetTokenUser()
	if err != nil {
		return false
	}
	us, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || !windows.EqualSid(them.User.Sid, us.User.Sid) {
		return false
	}
	var contained, n uint32
	if windows.GetTokenInformation(token, tokenIsAppContainer, (*byte)(unsafe.Pointer(&contained)), uint32(unsafe.Sizeof(contained)), &n) != nil || contained != 0 {
		return false
	}
	buf := make([]byte, 64)
	for {
		err := windows.GetTokenInformation(token, windows.TokenIntegrityLevel, &buf[0], uint32(len(buf)), &n)
		if err == nil {
			break
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) || n <= uint32(len(buf)) {
			return false
		}
		buf = make([]byte, n)
	}
	label := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0]))
	if label.Label.Sid == nil {
		return false
	}
	parts := strings.Split(label.Label.Sid.String(), "-")
	if len(parts) != 4 || parts[2] != "16" {
		return false
	}
	rid, err := strconv.ParseUint(parts[3], 10, 32)
	return err == nil && rid >= mediumIntegrityRID
}

// StopSession ends every process of the box e's running session under root:
// it reads the session's job record as JobMembers does, requires the same
// launching process, and stops each of the session's jobs through
// supervision.StopJob, which refuses a job that allows breakaway. A box with
// no running session has nothing to stop. The runtime calls it when it cannot withdraw a box's admission (ruling 49.2). Each
// failure is returned.
func StopSession(root string, e Entry) error {
	app, workspace, ok := identity.ParseBoxSubject(e.Subject)
	if !ok {
		return fmt.Errorf("box: %q is no box subject", e.Subject)
	}
	raw, err := readBoxRecord(filepath.Join(filepath.Clean(root), app, workspace, "job.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var r jobRecord
	if err := json.Unmarshal(raw, &r); err != nil || r.Format != jobRecordFormat || len(r.Jobs) > maxSessionJobs {
		return fmt.Errorf("box: the job record of %s does not read", e.Subject)
	}
	stopErr, closeErr := terminateSessionJobs(r, e.Subject, nil, nativeSessionStopOps())
	return errors.Join(stopErr, closeErr)
}

// terminateSessionJobs stops each job the record r names through
// supervision.StopJob, which refuses a job that allows breakaway. The
// launching process holds the jobs; it must be the one the record names and
// this account's own (trustedLauncher).
// A launcher that has ended took its jobs, which kill on close, with it.
// members, when set, receives waitable handles to the processes of jobs
// successfully stopped. Handle cleanup diagnostics are returned separately.
func terminateSessionJobs(r jobRecord, name string, members *[]windows.Handle, ops sessionStopOps) (stopErr, closeErr error) {
	if r.PID == 0 || len(r.Jobs) == 0 {
		return nil, nil
	}
	launcher, err := windows.OpenProcess(windows.PROCESS_DUP_HANDLE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, r.PID)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		// The launching process has ended; its jobs ended with it.
		return nil, nil
	}
	if err != nil {
		return fmt.Errorf("box: the launcher of %s: %w", name, err), nil
	}
	defer func() {
		if err := ops.closeHandle(launcher); err != nil {
			closeErr = errors.Join(closeErr, fmt.Errorf("box: closing the launcher of %s: %w", name, err))
		}
	}()
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(launcher, &created, &exited, &kernel, &user); err != nil {
		return fmt.Errorf("box: the launcher of %s: %w", name, err), nil
	}
	if filetime(created) != r.Created {
		// The pid names a later process; the session's launcher has ended.
		return nil, nil
	}
	if !trustedLauncher(launcher) {
		return fmt.Errorf("box: the launcher of %s is not this account's", name), nil
	}
	for _, value := range r.Jobs {
		var held []windows.Handle
		if members != nil {
			// The revocation path waits for these members, so they are read
			// before the stop; StopJob decides whether the job may end.
			var job windows.Handle
			if windows.DuplicateHandle(launcher, windows.Handle(value), windows.CurrentProcess(), &job, jobObjectQuery, false, 0) == nil {
				if forbidsBreakaway(job) {
					held = jobMembers(job)
				}
				if err := ops.closeHandle(job); err != nil {
					closeErr = errors.Join(closeErr, fmt.Errorf("box: closing a job query handle: %w", err))
				}
			}
		}
		if err := ops.stopJob(launcher, uintptr(value)); err != nil {
			stopErr = errors.Join(stopErr, fmt.Errorf("box: stopping %s: %w", name, err))
			closeErr = errors.Join(closeErr, closeSessionMembers(held, ops))
			continue
		}
		if members != nil {
			*members = append(*members, held...)
		}
	}
	return stopErr, closeErr
}
