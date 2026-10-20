// Package residency is model residency (oa:residency): the process that owns
// model memory, fills it once, proves it, holds it and lends it to engine
// providers through abstraction.storage/loan@1 (architect rulings
// 2026-11-22, Model loading A1; 2026-11-23, A1 to A7; 2026-11-24, 4a to 4d;
// provider kit CONTRACT.md KIT-MR1..KIT-MR15).
//
// A holding is one model by its storage manifest id, with one part per
// manifest role. Stage 2c holds a part as a sealed section (Windows) or a
// sealed memfd (Linux), and the engine copies it once. Stage 2b holds the
// weights of a GGUF model that lies as a plain file or a stored region on a
// local volume in device memory, when the first borrow accepts device
// parts with vk_nt handles and the lender has a device (KIT-MR9): exportable
// allocations of whole tensors, read only (KIT-MR10), beside a read-only
// file-backed section of the model file, which stays held against writing.
// A loan of it carries the weights mapping and one device part per
// allocation. Each holding is counted in one abstraction.resource lease per
// resource, and each loan whose borrower names its own lease joins that
// borrower lease to the holding's lease groups (KIT-MR14). Device memory is
// re-checked per 64 MiB chunk after a GPU reset, and a damaged chunk is
// refilled before the holding lends again (KIT-MR11).
//
// A holding is filled once from where its bytes lie (a plain file, a region,
// a DEFLATE member or an admitted OA package), stays resident after its
// last loan ends, so a restarted engine borrows it again without a second
// fill, and is given up when a resource lease of it ends, when its device
// is lost, or when the lender closes. Where the bytes came from never leaves
// the lender.
package residency

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"unicode"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/modelbytes"
	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	storage "github.com/openabstractions/abstraction-storage/go"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
	storagepack "github.com/openabstractions/abstraction-storage/go/modelpack"
)

// ResourceModel is the rights resource of one model, model:<manifest id>,
// that storage.BorrowAction is decided on (architect rulings 2026-11-23, A7).
func ResourceModel(model string) string { return "model:" + model }

// ErrUnknownModel: no store the resolver reads holds the model.
var ErrUnknownModel = errors.New("residency: no store holds the model")

// maxParts and maxPage are loan.thrift's bounds on a loan's parts and on a
// page of loans; maxContinuations bounds the page positions a lender keeps.
const (
	maxParts         = 128
	maxPage          = 64
	maxLaunch        = 128
	maxContinuations = 4096
)

// MaxLoansPerProgram and MaxLoansPerModel bound the loans one borrower
// program holds in force: 64 in all, one Loans page, and 8 of one model,
// which covers an engine restart's overlap and a chat and an embedding
// engine on one model (KIT-MR13; architect ruling 2026-11-24, R3). A borrow
// past either reads unavailable.
const (
	MaxLoansPerProgram = 64
	MaxLoansPerModel   = 8
)

// roleWeights is the manifest role a device form holds (KIT-MR9).
const roleWeights = "weights"

// Part is one entry of a model as the lender fills it: its manifest role,
// its sha256: digest and length, and the extent its bytes are read from when
// no admitted package holds them. The extent is lender-internal; no path
// reaches a borrower.
type Part struct {
	Role   string
	Digest string
	Length int64
	Extent modelfiles.Extent
}

// Resolver names a model's parts. Parts answers ErrUnknownModel for a
// manifest id no store holds.
type Resolver interface {
	Parts(ctx context.Context, model string) ([]Part, error)
}

// Authorizer decides action on resource for the borrowing program, the
// canonical path the transport proved. Any error refuses.
type Authorizer func(ctx context.Context, program, action, resource string) error

// Process is the borrowing process: Duplicate places a duplicate of one of
// this process's handles there with exactly access and returns its value
// there; DuplicateSame places one with the access the handle carries
// (DUPLICATE_SAME_ACCESS), as a device export is placed (KIT-MR10); Revoke
// closes such a value again when the borrow fails after it.
type Process interface {
	Duplicate(h uintptr, access uint32) (uintptr, error)
	DuplicateSame(h uintptr) (uintptr, error)
	Revoke(value uintptr)
}

// Caller is one call's verified peer: its program and, for a borrow, its
// process. Process is nil when the transport could not open the process.
type Caller struct {
	Program string
	Process Process
}

// Options configures a Lender. Resolver is required.
type Options struct {
	Resolver Resolver
	// Records proves a later fill of the same object by OA's span record
	// (INF-MS7); nil hashes every fill whole.
	Records *storagefiles.SpanRecords
	// Packages is OA's model store; a part it holds an admitted package of
	// is filled from the package and proved after the loan (INF-MP17).
	Packages *storagepack.Loader
	// Hold takes one lease per model per resource (KIT-MR14); nil counts
	// nothing.
	Hold Hold
	// Memory is the resource a model's sections are counted in (KIT-MR2),
	// "" for none.
	Memory string
	// Card is the card:<n> resource a model's device allocations are
	// counted in (KIT-MR9), "" for none.
	Card string
	// OpenDevice opens the adapter of Card. nil gives no model a device
	// form. After a lost device the next device fill opens it again.
	OpenDevice func() (Device, error)
	// TensorStarts reads the absolute data offsets of a GGUF object's
	// tensors in file order from r, size bytes (gguf ReadTensors). nil
	// gives no model a device form.
	TensorStarts func(r io.ReaderAt, size int64) ([]int64, error)
	// Groups is the resource service's lease groups (KIT-MR14); nil makes
	// no group call.
	Groups Groups
	// Authorize decides storage.BorrowAction; nil refuses every borrow.
	Authorize Authorizer
	// Logf receives one line per fill, eviction, loan end and failed group
	// call; nil is quiet.
	Logf func(format string, args ...any)
	// OnBattery reports whether the machine runs from its battery; a proof
	// behind a load is deferred then. nil is mains power.
	OnBattery func() (bool, error)
	// Disproved receives a part read from its extent whose bytes are not
	// its digest (modelfiles.ErrDigest): the resolver published a digest
	// the file no longer holds. A memory fill has failed and lent nothing;
	// a device form proven behind its load has been given up and its
	// borrowers asked to yield. nil does nothing.
	Disproved func(model string, part Part)
}

// Lender holds models and lends them.
type Lender struct {
	opts   Options
	ctx    context.Context
	cancel context.CancelFunc
	// filling runs one part's fill at a time, so a fill reads at the disk's
	// rate and two models never fill at once.
	filling sync.Mutex
	// behind counts the proofs running behind loads and the record writes
	// they left to retry; Close waits for them.
	behind sync.WaitGroup
	// records retries the span records a proof could not write at once.
	records recordWrites
	// journalLogged is set once a file's change journal failed to read and
	// the log said why.
	journalLogged atomic.Bool
	// beforeProof, when set (tests), is called as each proof behind a load
	// begins.
	beforeProof func(model string)
	// proved, when set (tests), hears each proof behind a load end.
	proved func(model string, err error)
	// earlyEnded, when set (tests), hears each fill that went on after its
	// form was lent end.
	earlyEnded func(model string, err error)

	// devMu guards dev, the open device of Options.Card.
	devMu sync.Mutex
	dev   Device

	mu       sync.Mutex
	holdings map[string]*holding
	ledger   map[string]*lent
	seq      uint64
	// pending are loans a borrow has counted against its program's limits
	// and not yet recorded or given up.
	pending  []*pendingLoan
	conts    map[string]position
	contList []string
	filled   int
	closed   bool
	// damaged are the files a proof found other bytes in, each with its
	// binding then: no holding of any model fills from or lends one until
	// it reads another binding, as a file fetched again does.
	damaged []damagedFile
}

// partDamaged reports that p's file is marked damaged: here, or in OA's
// catalogue by any lender.
func (l *Lender) partDamaged(p Part) bool {
	if l.fileDamaged(p.Extent.Path) {
		return true
	}
	packages := l.opts.Packages
	return packages != nil && packages.Catalogue().PlainDamaged(p.Digest, p.Extent.Path)
}

// damagedFile is a file a proof found other bytes in.
type damagedFile struct{ path, binding string }

// markDamaged records the file at path as damaged and gives up every
// holding with a part in it, under whichever model id, asking its
// borrowers to yield and ending their loans as damaged.
func (l *Lender) markDamaged(path, binding, why string) {
	l.noteDamaged(path, binding)
	l.mu.Lock()
	var also []*holding
	for _, h := range l.holdings {
		if slices.ContainsFunc(h.parts, func(r *resident) bool { return sameFile(r.Extent.Path, path) }) {
			also = append(also, h)
		}
	}
	l.mu.Unlock()
	var models []string
	for _, h := range also {
		l.evict(h, why)
		for _, r := range h.parts {
			if r.device != nil {
				l.yieldDamaged(h.model, r.device.lease)
			}
		}
		models = append(models, h.model)
	}
	l.endDamagedLoans(models...)
}

// noteDamaged records path, read with binding, as damaged, once: no fill
// or loan begun after it reads from the file.
func (l *Lender) noteDamaged(path, binding string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	d := damagedFile{path: path, binding: binding}
	if !slices.Contains(l.damaged, d) {
		l.damaged = append(l.damaged, d)
	}
}

// fileDamaged reports that path is a file markDamaged recorded and that it
// still reads the binding it had then. A file read anew (another binding)
// leaves the record.
func (l *Lender) fileDamaged(path string) bool {
	l.mu.Lock()
	damaged := slices.Clone(l.damaged)
	l.mu.Unlock()
	for _, d := range damaged {
		if !sameFile(d.path, path) {
			continue
		}
		if now := bindingOf(path); now != "" && d.binding != "" && now != d.binding {
			l.mu.Lock()
			l.damaged = slices.DeleteFunc(l.damaged, func(e damagedFile) bool { return e == d })
			l.mu.Unlock()
			l.logf("residency: a file marked damaged reads anew and is lent from again")
			continue
		}
		return true
	}
	return false
}

// sameFile reports that a and b name one file; a path that cannot be
// compared names none of the other's.
func sameFile(a, b string) bool {
	same, err := identity.SameFile(a, b)
	return err == nil && same
}

// bindingOf is the binding of the file at path, "" when it does not read.
func bindingOf(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := modelfiles.FileBinding(f.Fd())
	if err != nil {
		return ""
	}
	return b
}

// holding is one resident model.
type holding struct {
	model string
	// device is set when the borrow that started the fill accepts device
	// parts (KIT-MR9).
	device bool
	// promise is set when that borrow also accepts promise parts: a
	// recorded object's device form is then lent while it fills.
	promise bool
	ready   chan struct{}
	err     error
	// fill is the fill's context: it ends when the lender closes, or when
	// every borrow that waited for the fill has given up waiting (waiters
	// counts them, under the lender's mu), so no fill runs for nobody.
	fill    context.Context
	abandon context.CancelFunc
	waiters int
	parts   []*resident
	// leases is the memory lease counting the model's sections.
	leases []holdingLease
	stop   chan struct{}
	gone   bool
	// kept is set, under the lender's mu, once a loan without
	// give_up_after was lent from the holding: it stays for its life.
	kept bool
	// placed is set, under the lender's mu, once every part is in place.
	// A device fill that ends before it gives up its form's holding at the
	// placement; one that ends after it finds the holding placed.
	placed bool

	// Guarded by the lender's mu: resets counts GPU resets seen and checked
	// the count the last full re-check covered (KIT-MR11); damaged is set
	// while a failed chunk is refilled (modelfiles.ErrDamaged: the holding
	// lends nothing); checking is closed when the running re-check ends.
	resets, checked uint64
	damaged         bool
	checking        chan struct{}
}

// resident is one part: a section, kept by the holding's own Section.Hold,
// or a device form.
type resident struct {
	Part
	section *modelfiles.Section
	keep    func()
	device  *deviceForm
	// trusted is set on a section filled from a package whose fill was
	// proven once on this computer (the catalogue's FillProven).
	trusted bool
	// told is set on a section whose package proof tells this lender its
	// outcome; outcome holds it once told, 0 before.
	told    bool
	outcome atomic.Int32
	// proofEnded, set on a section filled from a package, is closed when
	// its package proof first tells its outcome.
	proofEnded chan struct{}
	endProof   sync.Once
}

// lent is one ledger row.
type lent struct {
	seq     uint64
	program string
	// launch names the process the loan was made for, in the caller's
	// words: loan@1's launch, lend@2's program.
	launch   string
	loan     loan.Loan
	sections []*modelfiles.Loan
	devices  []*deviceForm
	lease    *modelbytes.Lease
	// resourceLease is the borrower's abstraction.resource lease for the
	// engine, empty for none (STO-N8); the lender's lease-group calls name it
	// (KIT-MR14). grouped are the holding leases it joined.
	resourceLease string
	grouped       []string
	// meta is set for a loan made through lend@2.
	meta *lendMeta
	// ended is a lend@2 loan's ended pipe, nil for loan@1.
	ended *endedPipe
	// promised are the device forms the loan lends promise parts of, and
	// ready each promise part's ready pipe in the borrower, by its index
	// in loan.Parts.
	promised []*deviceForm
	ready    map[int]int64
	// awaiting is set on a loan whose proven is false: it reads one release
	// byte before any cause, and released is set once it is written.
	// unproven are the section parts unproven at Lend.
	awaiting bool
	released bool
	unproven []*resident
	// giveUpAfter is set on a loan lent with give_up_after: when
	// it ends, the holding leaves memory once its proof has ended, if
	// flagged loans alone have borrowed it and nobody borrows it now.
	giveUpAfter bool
}

// pendingLoan is one borrow between its limit check and its ledger row.
type pendingLoan struct {
	program string
	model   string
}

// position is a page position Loans issued.
type position struct {
	program string
	after   uint64
}

// New returns a lender with no holding.
func New(o Options) *Lender {
	ctx, cancel := context.WithCancel(context.Background())
	return &Lender{opts: o, ctx: ctx, cancel: cancel, holdings: map[string]*holding{},
		ledger: map[string]*lent{}, conts: map[string]position{}}
}

func (l *Lender) logf(format string, args ...any) {
	if l.opts.Logf != nil {
		l.opts.Logf(format, args...)
	}
}

func refuse(outcome loan.BorrowOutcome, detail string) loan.BorrowResult {
	return loan.BorrowResult{Outcome: outcome, Detail: detail}
}

// Borrow lends model to the engine the caller is about to launch, named by
// launch in the caller's own words. Every mapping part is a read-only
// section whose handle, and the lease's write end, are values in the
// caller's process; a borrow that accepts device parts with vk_nt handles
// also receives the device parts of a device holding (KIT-MR9).
// resourceLease is the caller's own abstraction.resource lease for that
// engine, empty for none (STO-N8): the loan joins it to the holding's lease
// groups (KIT-MR14).
func (l *Lender) Borrow(ctx context.Context, c Caller, model, launch string, accepts []loan.Delivery, devices []loan.DeviceHandle, resourceLease string) loan.BorrowResult {
	return l.borrow(ctx, c, model, launch, accepts, devices, resourceLease, false, false)
}

// borrow is Borrow; promise is set for a lend@2 caller whose accepts list
// promise, which may be lent device parts still being filled.
// loan@1 has no ready pipe and never lends one. giveUpAfter marks the loan
// as wanting no holding after it.
func (l *Lender) borrow(ctx context.Context, c Caller, model, launch string, accepts []loan.Delivery, devices []loan.DeviceHandle, resourceLease string, promise, giveUpAfter bool) loan.BorrowResult {
	switch {
	case modelfiles.CheckDigest(model) != nil:
		return refuse(loan.BorrowOutcomeInvalid, "model is not a storage manifest id (sha256: and 64 lower-case hex digits)")
	case !validLaunch(launch):
		return refuse(loan.BorrowOutcomeInvalid, "launch is 1 to 128 characters with no control character")
	case resourceLease != "" && !validLaunch(resourceLease):
		return refuse(loan.BorrowOutcomeInvalid, "resource_lease is at most 128 characters with no control character")
	case len(accepts) == 0 || len(accepts) > 4:
		return refuse(loan.BorrowOutcomeInvalid, "accepts names 1 to 4 deliveries")
	case len(devices) > 7:
		return refuse(loan.BorrowOutcomeInvalid, "devices names at most 7 handle types")
	}
	if l.opts.Authorize == nil {
		return refuse(loan.BorrowOutcomeNotPermitted, "the caller does not hold "+storage.BorrowAction+" on this model")
	}
	if err := l.opts.Authorize(ctx, c.Program, storage.BorrowAction, ResourceModel(model)); err != nil {
		return borrowRefusal(err)
	}
	// Every loan carries a mapping part of each role; device parts come
	// beside the weights mapping (STO-N7).
	if !slices.Contains(accepts, loan.DeliveryMapping) {
		return refuse(loan.BorrowOutcomeNoAcceptableDelivery, "this lender lends a mapping part of every role")
	}
	device := slices.Contains(accepts, loan.DeliveryDevice) && slices.Contains(devices, loan.DeviceHandleVkNt)
	promise = promise && device
	if c.Process == nil {
		return refuse(loan.BorrowOutcomeUnavailable, "the lender cannot reach the borrowing process")
	}
	reserved, detail := l.reserve(c.Program, model)
	if detail != "" {
		return refuse(loan.BorrowOutcomeUnavailable, detail)
	}
	// A borrow whose caller stopped waiting before its loan was made
	// gives up a holding nobody borrows and no loan keeps: one it filled,
	// or one it waited for while the fill ended. The engine that stopped
	// waiting then reads the model alone.
	lent := false
	defer func() {
		if !lent && ctx.Err() != nil {
			l.giveUp(model, "the borrow that waited for it stopped waiting", true)
		}
	}()
	defer l.unreserve(reserved)
	// A holding given up while this borrow waited (a lost device, a chunk
	// that could not be repaired) is filled again once.
	for attempt := 0; ; attempt++ {
		h, err := l.holding(ctx, model, device, promise)
		switch {
		case errors.Is(err, ErrUnknownModel):
			return refuse(loan.BorrowOutcomeUnknownModel, "no store holds this model")
		case errors.Is(err, errBusy):
			return refuse(loan.BorrowOutcomeBusy, "the model is still being filled")
		case errors.Is(err, errDamaged):
			return refuse(loan.BorrowOutcomeUnavailable, "the model's file is damaged on disk; nothing is lent from it until it is fetched again")
		case errors.Is(err, errGivenUp) && attempt < 2:
			// A fill every earlier borrower stopped waiting for stopped
			// before this borrow joined it.
			continue
		case err != nil:
			return refuse(loan.BorrowOutcomeUnavailable, "the model could not be placed in memory")
		}
		err = l.verified(ctx, h)
		if err == nil && !promise {
			// A borrower that takes no promise is lent filled parts.
			err = l.waitFills(ctx, h)
		}
		if err == nil && ctx.Err() != nil {
			return refuse(loan.BorrowOutcomeBusy, "the borrow stopped waiting")
		}
		if err == nil {
			if result := l.checkBorrow(ctx, c.Program, h); result != nil {
				return *result
			}
			var result loan.BorrowResult
			result, err = l.lend(c, h, launch, resourceLease, reserved, device, promise, giveUpAfter)
			if err == nil {
				lent = true
				return result
			}
		}
		switch {
		case errors.Is(err, errDamaged):
			return refuse(loan.BorrowOutcomeUnavailable, "the model's file is damaged on disk; nothing is lent from it until it is fetched again")
		case errors.Is(err, errBusy):
			return refuse(loan.BorrowOutcomeBusy, "the model's device memory is being re-checked")
		case errors.Is(err, errGivenUp) && attempt < 2:
			continue
		}
		l.logf("residency: a loan of %s to %s was not made: %v", model, launch, err)
		return refuse(loan.BorrowOutcomeUnavailable, "the model could not be lent")
	}
}

func borrowRefusal(err error) loan.BorrowResult {
	result := refuse(loan.BorrowOutcomeNotPermitted, "the caller does not hold "+storage.BorrowAction+" on this model")
	var policy *borrowRightsError
	if !errors.As(err, &policy) {
		return result
	}
	switch policy.decision {
	case rights.DecisionOutcomeUnavailable:
		return refuse(loan.BorrowOutcomeUnavailable, "the Rights decision is unavailable")
	case rights.DecisionOutcomeDenied, rights.DecisionOutcomeNotGranted:
		decision := rights.RefusalDecisionNotGranted
		if policy.decision == rights.DecisionOutcomeDenied {
			decision = rights.RefusalDecisionDenied
		}
		result.Refusal = &rights.RefusalDetail{Source: rights.RefusalSourceRights, Decision: decision, Ask: rights.RefusalAskNone, Action: storage.BorrowAction}
	}
	return result
}

// A cached holding proves its bytes. Before each handle effect, the current
// native caller needs the same live manifest and a fresh exact decision.
func (l *Lender) checkBorrow(ctx context.Context, program string, h *holding) *loan.BorrowResult {
	caller, bound := ctx.Value(borrowPeerKey{}).(boundBorrower)
	if !bound {
		return nil
	}
	parts, err := l.opts.Resolver.Parts(ctx, h.model)
	if err != nil || len(parts) != len(h.parts) || !slices.EqualFunc(parts, h.parts, func(current Part, held *resident) bool {
		return current.Role == held.Role && current.Digest == held.Digest && current.Length == held.Length
	}) {
		// A name-addressed id keeps its name while its bytes change: the
		// next borrow fills what the store publishes now. Loans already
		// made keep their sections until they end.
		l.evict(h, "its store no longer publishes the proved parts")
		result := refuse(loan.BorrowOutcomeUnknownModel, "the current store no longer holds the proved model")
		return &result
	}
	if ctx.Err() != nil || caller.recheck() != nil {
		result := refuse(loan.BorrowOutcomeUnavailable, "the borrowing process is no longer bound")
		return &result
	}
	caller.effect = true
	ctx = context.WithValue(ctx, borrowPeerKey{}, caller)
	if err := l.opts.Authorize(ctx, program, storage.BorrowAction, ResourceModel(h.model)); err != nil {
		result := borrowRefusal(err)
		return &result
	}
	return nil
}

var (
	errBusy = errors.New("residency: the holding is still being filled")
	// errDamaged: a part's file is marked damaged in OA's catalogue since
	// a proof found other bytes in it, and nothing fills from it until the
	// runtime has replaced it.
	errDamaged = errors.New("residency: the model's file is marked damaged")
	errGivenUp = errors.New("residency: the holding was given up")
)

// reserve counts one more loan of model against program's limits, before
// any fill (KIT-MR13). It answers the refusal detail when a limit is
// reached; otherwise the reservation, which the loan's ledger row replaces
// under the same lock, or unreserve gives up when no loan was made.
func (l *Lender) reserve(program, model string) (reserved *pendingLoan, detail string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	all, same := 0, 0
	count := func(p, m string) {
		if identity.SameSubjectProgram(p, program) {
			all++
			if m == model {
				same++
			}
		}
	}
	for _, row := range l.ledger {
		count(row.program, row.loan.Model)
	}
	for _, p := range l.pending {
		count(p.program, p.model)
	}
	switch {
	case all >= MaxLoansPerProgram:
		return nil, fmt.Sprintf("loan limit: %d loans in force", MaxLoansPerProgram)
	case same >= MaxLoansPerModel:
		return nil, fmt.Sprintf("loan limit: %d loans of this model in force", MaxLoansPerModel)
	}
	reserved = &pendingLoan{program: program, model: model}
	l.pending = append(l.pending, reserved)
	return reserved, ""
}

// unreserve drops r from the pending loans. A reservation the loan's ledger
// row replaced already is no change.
func (l *Lender) unreserve(r *pendingLoan) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropReservation(r)
}

func (l *Lender) dropReservation(r *pendingLoan) {
	for i, p := range l.pending {
		if p == r {
			l.pending = slices.Delete(l.pending, i, i+1)
			return
		}
	}
}

func validLaunch(s string) bool {
	if s == "" || len(s) > maxLaunch {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// holding answers model's ready holding, filling it once: a borrower that
// arrives during the fill waits for it until ctx ends. A fill whose every
// waiting borrower has stopped waiting stops too, and its holding is given
// up (errGivenUp). device asks a new holding for a device form.
func (l *Lender) holding(ctx context.Context, model string, device, promise bool) (*holding, error) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, errors.New("residency: the lender is closed")
	}
	h := l.holdings[model]
	if h == nil {
		h = &holding{model: model, device: device, promise: promise, ready: make(chan struct{}), stop: make(chan struct{})}
		h.fill, h.abandon = context.WithCancel(l.ctx)
		l.holdings[model] = h
		go l.fillHolding(h)
	}
	h.waiters++
	l.mu.Unlock()
	select {
	case <-h.ready:
		l.mu.Lock()
		h.waiters--
		l.mu.Unlock()
		return h, h.err
	case <-ctx.Done():
		// The fill stops under the lock, so a borrower that joins it later
		// sees it stopped (errGivenUp) and starts a new one.
		l.mu.Lock()
		h.waiters--
		// The fill's end is decided under the same lock: placed or gone
		// is a fill that ended.
		stops := h.waiters == 0 && !h.placed && !h.gone
		if stops {
			h.abandon()
		}
		l.mu.Unlock()
		if stops {
			l.logf("residency: the fill of %s stops: every borrow that waited for it has given up", model)
		}
		return nil, errBusy
	}
}

// fillHolding resolves h's model and fills its parts one at a time: the
// weights in device memory first when h asks for a device form and the
// model takes one, then the sections, counted in one memory lease. A failed
// fill leaves the map, so the next borrow tries again.
func (l *Lender) fillHolding(h *holding) {
	defer close(h.ready)
	defer h.abandon()
	parts, err := l.opts.Resolver.Parts(h.fill, h.model)
	if err == nil && (len(parts) == 0 || len(parts) > maxParts) {
		err = fmt.Errorf("residency: %s has %d parts; a loan carries 1 to %d", h.model, len(parts), maxParts)
	}
	if err == nil {
		for _, p := range parts {
			if l.partDamaged(p) {
				err = fmt.Errorf("%w: %s %s", errDamaged, h.model, p.Role)
				break
			}
		}
	}
	devIndex := -1
	var form *deviceForm
	if err == nil && h.device {
		for i, p := range parts {
			if p.Role != roleWeights || validPart(p) != nil {
				continue
			}
			l.filling.Lock()
			d, derr := l.fillDevice(h.fill, h.model, p, maxParts-len(parts), h.promise)
			l.filling.Unlock()
			if derr != nil && h.fill.Err() != nil {
				err = fmt.Errorf("%w: its fill stopped: %v", errGivenUp, h.fill.Err())
			} else if derr != nil {
				l.logf("residency: %s's weights are lent from memory: %v", h.model, derr)
			} else {
				devIndex, form = i, d
			}
			break
		}
	}
	var total int64
	for i, p := range parts {
		if i != devIndex {
			total += p.Length
		}
	}
	// The sections share one memory lease, which ends when the last of
	// them is freed; the holding keeps it until its fill ends.
	var mem *shared
	var memLost <-chan struct{}
	if err == nil && l.opts.Hold != nil && l.opts.Memory != "" && total > 0 {
		held, herr := l.opts.Hold(l.ctx, l.opts.Memory, total, holdingLabel(h.model))
		if herr != nil {
			err = fmt.Errorf("residency: memory for %s: %w", h.model, herr)
		} else {
			h.leases = append(h.leases, holdingLease{resource: l.opts.Memory, lease: held.Lease})
			memLost, mem = held.Lost, newShared(1, held.Release)
		}
	}
	for i, p := range parts {
		if err != nil {
			break
		}
		if i == devIndex {
			h.parts = append(h.parts, &resident{Part: p, device: form})
			continue
		}
		var r *resident
		if r, err = l.fillPart(h.fill, h.model, p, mem); err == nil {
			h.parts = append(h.parts, r)
		}
	}
	if mem != nil {
		mem.done()
	}
	if err != nil && h.fill.Err() != nil && !errors.Is(err, errGivenUp) {
		err = fmt.Errorf("%w: its fill stopped: %v", errGivenUp, err)
	}
	l.mu.Lock()
	if err == nil {
		err = form.failed()
	}
	// The last waiter gives the fill up under this lock: a fill it gave up
	// as its last part was read is freed, never left resident for nobody.
	if err == nil && h.fill.Err() != nil {
		err = fmt.Errorf("%w: its fill stopped: %v", errGivenUp, h.fill.Err())
	}
	gone := h.gone
	switch {
	case err == nil:
		h.placed = true
		l.filled++
	case !gone:
		h.err, h.gone = err, true
		if l.holdings[h.model] == h {
			delete(l.holdings, h.model)
		}
	}
	l.mu.Unlock()
	if err != nil {
		l.logf("residency: %s was not placed in memory: %v", h.model, err)
		if !gone {
			close(h.stop)
			h.free()
		}
		if form != nil && devIndex >= len(h.parts) {
			form.give()
		}
		return
	}
	for _, lost := range []<-chan struct{}{memLost, formLost(form)} {
		if lost != nil {
			go func(lost <-chan struct{}) {
				select {
				case <-lost:
					l.evict(h, "its resource lease ended")
				case <-h.stop:
				}
			}(lost)
		}
	}
	devices := 0
	if form != nil {
		devices = len(form.allocs)
	}
	l.logf("residency: %s is resident in %d parts and %d device allocations", h.model, len(h.parts), devices)
}

func formLost(d *deviceForm) <-chan struct{} {
	if d == nil {
		return nil
	}
	return d.lost
}

func validPart(p Part) error {
	if err := modelfiles.CheckDigest(p.Digest); err != nil || p.Length <= 0 || !validRole(p.Role) {
		return fmt.Errorf("residency: a part with role %q, digest %q and length %d", p.Role, p.Digest, p.Length)
	}
	return nil
}

// fillPart fills one section: from its admitted package when OA's model
// store holds one, from its extent otherwise. mem counts it.
func (l *Lender) fillPart(ctx context.Context, model string, p Part, mem *shared) (*resident, error) {
	if err := validPart(p); err != nil {
		return nil, fmt.Errorf("%s names %w", model, err)
	}
	l.filling.Lock()
	defer l.filling.Unlock()
	var r *resident
	if packages := l.opts.Packages; packages != nil {
		if rep, ok := packages.Package(p.Digest); ok {
			var err error
			r, err = l.held(p, mem, func(release func()) (*modelfiles.Section, error) {
				s, _, err := packages.Fill(l.ctx, rep, p.Digest, p.Length, release)
				return (*modelfiles.Section)(s), err
			})
			if err == nil {
				// The proof runs after the loan at idle priority; a damaged
				// section gives the holding up, and the next borrow fills
				// it again. Its outcome releases the loans that
				// wait for it.
				// A package proven here reads p at Lend. One never proven
				// here was checked beside its fill as its spans completed;
				// its loans read that check's outcome.
				r.trusted = packages.ProvenHere(rep, p.Digest)
				r.told = true
				res := r
				res.proofEnded = make(chan struct{})
				packages.ProveTold((*storagefiles.Section)(r.section), rep, func(o storagepack.ProofOutcome, err error) {
					res.outcome.CompareAndSwap(0, int32(o))
					defer res.endProof.Do(func() { close(res.proofEnded) })
					if o == storagepack.ProofDamaged || o == storagepack.ProofCopyDamaged {
						l.logf("residency: %s %s failed its proof: %v", model, p.Role, err)
						// The loans of this section read d, whatever release
						// byte they read before; a later holding's loans of the
						// same model stay.
						l.endDamagedWhere(func(row *lent) bool { return slices.Contains(row.unproven, res) })
						l.mu.Lock()
						h := l.holdings[model]
						l.mu.Unlock()
						if h != nil {
							l.evict(h, "a part failed its proof")
						}
					}
					l.releaseLoans()
				})
				return r, nil
			}
			l.logf("residency: %s %s is filled from where it lies: its package did not load: %v", model, p.Role, err)
		}
	}
	r, err := l.held(p, mem, func(release func()) (*modelfiles.Section, error) {
		if l.opts.Records != nil {
			s, err := l.opts.Records.Fill(ctx, p.Extent, p.Digest, release)
			return (*modelfiles.Section)(s), err
		}
		return modelfiles.Fill(ctx, p.Extent, p.Digest, release)
	})
	if errors.Is(err, modelfiles.ErrDigest) && l.opts.Disproved != nil {
		l.opts.Disproved(model, p)
	}
	return r, err
}

// held fills through fill, counted in mem until the section is freed, and
// keeps the section resident with its own Hold.
func (l *Lender) held(p Part, mem *shared, fill func(release func()) (*modelfiles.Section, error)) (*resident, error) {
	release := func() {}
	if mem != nil {
		mem.add()
		release = mem.done
	}
	s, err := fill(release)
	if err != nil {
		return nil, err
	}
	keep, err := s.Hold()
	if err != nil {
		//unchecked: closing a section this lender never lent
		s.Close()
		return nil, err
	}
	return &resident{Part: p, section: s, keep: keep}, nil
}

func validRole(role string) bool {
	if role == "" || len(role) > 128 {
		return false
	}
	for _, c := range []byte(role) {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == ':' || c == '-') {
			return false
		}
	}
	return true
}

// free closes each section to new loans and drops the holding's own keep,
// and gives each device form up: a part is freed now, or when its last loan
// ends.
func (h *holding) free() {
	for _, r := range h.parts {
		if r.device != nil {
			r.device.give()
			continue
		}
		//unchecked: Close always succeeds; it marks the section closed
		r.section.Close()
		r.keep()
	}
}

// evict gives h up once.
func (l *Lender) evict(h *holding, why string) {
	l.mu.Lock()
	if h.gone {
		l.mu.Unlock()
		return
	}
	l.leave(h)
	l.mu.Unlock()
	l.freeGone(h, why)
}

// leave marks h gone and takes it out of the holdings, under the lender's
// mu.
func (l *Lender) leave(h *holding) {
	h.gone = true
	if l.holdings[h.model] == h {
		delete(l.holdings, h.model)
	}
}

// freeGone frees h, which leave marked gone: its sections close, its
// memory lease ends with the last of them, and its device forms are given
// up.
func (l *Lender) freeGone(h *holding, why string) {
	close(h.stop)
	h.free()
	l.logf("residency: %s leaves memory: %s", h.model, why)
}

// lend duplicates each part's handle and the lease's write end into the
// caller's process, records the loan and joins its resource lease to the
// holding's lease groups. device lends a device form's device parts beside
// its mapping.
func (l *Lender) lend(c Caller, h *holding, launch, resourceLease string, reserved *pendingLoan, device, promise, giveUpAfter bool) (loan.BorrowResult, error) {
	// A file marked damaged after this holding filled lends nothing more.
	for _, r := range h.parts {
		if l.fileDamaged(r.Extent.Path) {
			return loan.BorrowResult{}, fmt.Errorf("%w: %s %s", errDamaged, h.model, r.Role)
		}
	}
	l.mu.Lock()
	switch {
	case h.gone:
		l.mu.Unlock()
		return loan.BorrowResult{}, errGivenUp
	case h.damaged || h.checked != h.resets:
		// A reset came after this borrow's re-check: no loan is made from
		// an unverified chunk (KIT-MR11).
		l.mu.Unlock()
		return loan.BorrowResult{}, fmt.Errorf("%w: a re-check is due", errGivenUp)
	}
	l.mu.Unlock()
	lease, err := modelbytes.NewLease()
	if err != nil {
		return loan.BorrowResult{}, err
	}
	var sections []*modelfiles.Loan
	var forms, promised []*deviceForm
	var values []uintptr
	var ready map[int]int64
	var unproven []*resident
	undo := func() {
		for _, s := range sections {
			s.End()
		}
		for _, d := range forms {
			d.loanEnded()
		}
		for _, v := range values {
			c.Process.Revoke(v)
		}
		lease.Close()
	}
	id, err := newID()
	if err != nil {
		undo()
		return loan.BorrowResult{}, err
	}
	b := backing
	result := loan.Loan{ID: id, Model: h.model, Residence: loan.ResidenceMemory, Proven: true}
	for _, r := range h.parts {
		if r.device != nil {
			if !r.device.lent() {
				undo()
				return loan.BorrowResult{}, errGivenUp
			}
			forms = append(forms, r.device)
			result.Proven = result.Proven && r.device.proven.Load()
			parts, readies, err := r.device.loanParts(c.Process, &values, device, promise)
			if err != nil {
				undo()
				if failed := l.failedFill(h, r.device); failed != nil {
					return loan.BorrowResult{}, failed
				}
				return loan.BorrowResult{}, fmt.Errorf("%s: %w", r.Role, err)
			}
			for i, v := range readies {
				if ready == nil {
					ready = map[int]int64{}
				}
				ready[len(result.Parts)+i] = v
			}
			if len(readies) > 0 {
				promised = append(promised, r.device)
			}
			if len(parts) > 1 {
				result.Residence = loan.ResidenceDevice
			}
			result.Parts = append(result.Parts, parts...)
			continue
		}
		s, err := r.section.LendTo(func(src uintptr, access uint32) (uintptr, error) { return c.Process.Duplicate(src, access) })
		if err != nil {
			undo()
			return loan.BorrowResult{}, fmt.Errorf("%s: %w", r.Role, err)
		}
		sections = append(sections, s)
		values = append(values, s.Handle())
		result.Parts = append(result.Parts, loan.Part{Role: r.Role, Digest: r.Digest, Length: r.Length,
			Delivery: loan.DeliveryMapping, Backing: &b, Handle: int64(s.Handle()), Offset: 0, Writable: false})
		if !r.section.Proven() {
			result.Proven = false
			unproven = append(unproven, r)
		}
	}
	end, err := c.Process.Duplicate(lease.Writer().Fd(), leaseAccess)
	if err != nil {
		undo()
		return loan.BorrowResult{}, fmt.Errorf("the lease: %w", err)
	}
	values = append(values, end)
	lease.Lent()
	result.Lease = int64(end)
	row := &lent{program: c.Program, launch: launch, loan: result, sections: sections, devices: forms, lease: lease, resourceLease: resourceLease,
		promised: promised, ready: ready, awaiting: !result.Proven, unproven: unproven, giveUpAfter: giveUpAfter}
	l.mu.Lock()
	if h.gone || h.damaged || h.checked != h.resets {
		// A reset or a damaged chunk came while the handles were placed:
		// the loan waits for the re-check (KIT-MR11).
		l.mu.Unlock()
		undo()
		return loan.BorrowResult{}, fmt.Errorf("%w: a re-check came due while the loan was made", errGivenUp)
	}
	l.seq++
	row.seq = l.seq
	l.ledger[id] = row
	h.kept = h.kept || !giveUpAfter
	l.dropReservation(reserved)
	l.mu.Unlock()
	go func() {
		<-lease.Done()
		if l.drop(row) {
			l.logf("residency: loan %s of %s ended: its engine released the lease", id, h.model)
		}
	}()
	l.logf("residency: loan %s of %s to %s", id, h.model, launch)
	l.group(row, h)
	// A proof that failed before this loan joined its groups asked the
	// groups to yield without it: it is asked now.
	for _, d := range forms {
		if d.disproved.Load() {
			l.yieldDamaged(h.model, d.lease)
		}
	}
	return loan.BorrowResult{Outcome: loan.BorrowOutcomeLent, Loan: &result}, nil
}

// drop removes row from the ledger, ends its section and device loans and
// its lease-group records, once. The holding stays resident.
func (l *Lender) drop(row *lent) bool {
	l.mu.Lock()
	if l.ledger[row.loan.ID] != row {
		l.mu.Unlock()
		return false
	}
	delete(l.ledger, row.loan.ID)
	ended := row.ended
	l.mu.Unlock()
	ended.end(endedReturned)
	for _, s := range row.sections {
		s.End()
	}
	for _, d := range row.devices {
		d.loanEnded()
	}
	l.ungroup(row)
	if row.giveUpAfter {
		go l.giveUpAfterProof(row.loan.Model, row.devices, row.unproven)
	}
	return true
}

func newID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "loan-" + hex.EncodeToString(b[:]), nil
}

func validName(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, c := range []byte(s) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

// Return ends one of the caller's loans before its engine releases it. The
// section and device loans end now; the lease pipe's read end is closed when
// the engine closes its end, since a blocked pipe read cannot be cut short
// (KIT-MR6).
func (l *Lender) Return(c Caller, id string) loan.ReturnResult {
	if !validName(id, 64) {
		return loan.ReturnResult{Outcome: loan.ReturnOutcomeInvalid, Detail: "a loan id is 1 to 64 ASCII letters, digits, '_', '.' or '-'"}
	}
	l.mu.Lock()
	row := l.ledger[id]
	l.mu.Unlock()
	if row == nil {
		return loan.ReturnResult{Outcome: loan.ReturnOutcomeUnknown, Detail: "no loan in force has this id"}
	}
	if !identity.SameSubjectProgram(row.program, c.Program) {
		return loan.ReturnResult{Outcome: loan.ReturnOutcomeNotPermitted, Detail: "only the borrowing program returns its loan"}
	}
	if !l.drop(row) {
		return loan.ReturnResult{Outcome: loan.ReturnOutcomeUnknown, Detail: "no loan in force has this id"}
	}
	l.logf("residency: loan %s of %s returned", id, row.loan.Model)
	return loan.ReturnResult{Outcome: loan.ReturnOutcomeReturned}
}

// pageOverhead bounds the bytes of a Loans reply besides its loans: the
// frame's envelope, the page's other fields and their indentation.
// loanIndent is the indentation each line of a loan gains in the reply,
// where it sits four levels deep (result, value, page, list).
const (
	pageOverhead = 4 << 10
	loanIndent   = 8
)

// loanReplyBytes bounds the bytes one loan takes in a Loans reply.
func loanReplyBytes(v *loan.Loan) int {
	b, err := loan.ToJSON(v)
	if err != nil {
		// A loan this lender recorded encodes; a bound past any real one
		// keeps the page inside its frame.
		return MaxFrameBytes / maxPage
	}
	return len(b) + (bytes.Count(b, []byte{'\n'})+1)*loanIndent + 2
}

// Loans pages the caller's own loans in force, oldest first: at most limit
// of them, and fewer when more would carry the encoded reply past
// MaxFrameBytes (KIT-MR6). A page cut short is not complete and names its
// continuation.
func (l *Lender) Loans(c Caller, continuation string, limit int64) loan.LoanPage {
	invalid := loan.LoanPage{Outcome: loan.LoansOutcomeInvalid, Loans: []loan.Loan{}}
	if limit < 1 || limit > maxPage || len(continuation) > 256 {
		return invalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var after uint64
	if continuation != "" {
		p, ok := l.conts[continuation]
		if !ok || !identity.SameSubjectProgram(p.program, c.Program) {
			return invalid
		}
		after = p.after
	}
	var rows []*lent
	for _, row := range l.ledger {
		if row.seq > after && identity.SameSubjectProgram(row.program, c.Program) {
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, func(a, b *lent) int { return cmp.Compare(a.seq, b.seq) })
	page := loan.LoanPage{Outcome: loan.LoansOutcomePage, Loans: []loan.Loan{}, Complete: true}
	size := pageOverhead
	for i, row := range rows {
		cost := loanReplyBytes(&row.loan)
		if int64(i) == limit || (i > 0 && size+cost > MaxFrameBytes) {
			page.Complete = false
			page.Continuation = l.position(c.Program, rows[i-1].seq)
			break
		}
		size += cost
		page.Loans = append(page.Loans, row.loan)
	}
	return page
}

// position records a page position and names it; l.mu is held. The oldest
// positions are forgotten past maxContinuations, and read invalid.
func (l *Lender) position(program string, after uint64) string {
	l.seq++
	name := "page-" + strconv.FormatUint(l.seq, 10)
	l.conts[name] = position{program: program, after: after}
	l.contList = append(l.contList, name)
	if len(l.contList) > maxContinuations {
		delete(l.conts, l.contList[0])
		l.contList = l.contList[1:]
	}
	return name
}

// GPUReset is a GPU reset the provider's fault handling saw (resource
// RES-G2): every device holding gets a full re-check before its next loan
// (KIT-MR11). A holding whose device was lost is given up at that re-check,
// and the next borrow fills it again.
func (l *Lender) GPUReset(why string) {
	l.mu.Lock()
	for _, h := range l.holdings {
		h.resets++
	}
	n := len(l.holdings)
	l.mu.Unlock()
	if n > 0 {
		l.logf("residency: a GPU reset (%s): device holdings are re-checked before their next loan", why)
	}
}

// verified waits until h may lend: no re-check due and no chunk damaged. A
// due re-check runs once, on its own goroutine, and every borrow of h waits
// for it until its ctx ends (busy).
func (l *Lender) verified(ctx context.Context, h *holding) error {
	for {
		l.mu.Lock()
		if h.gone {
			l.mu.Unlock()
			return errGivenUp
		}
		if ch := h.checking; ch != nil {
			l.mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return errBusy
			}
		}
		if h.checked == h.resets && !h.damaged {
			l.mu.Unlock()
			return nil
		}
		ch := make(chan struct{})
		h.checking = ch
		resets := h.resets
		l.mu.Unlock()
		go l.recheck(h, resets, ch)
	}
}

// recheck reads every chunk of h's device forms back and compares it with
// its digest (KIT-MR11). A device that fails the read is given up with the
// holding. A chunk that differs marks the holding damaged: it is refilled
// from the held file and proved again, and the borrowers of the card lease
// are asked to yield, so each engine restarts on the repaired holding. A
// chunk that stays damaged gives the holding up.
func (l *Lender) recheck(h *holding, resets uint64, done chan struct{}) {
	ok := true
	defer func() {
		l.mu.Lock()
		h.checking = nil
		if ok {
			h.checked = max(h.checked, resets)
		}
		l.mu.Unlock()
		close(done)
	}()
	for _, r := range h.parts {
		d := r.device
		if d == nil {
			continue
		}
		bad, err := d.check()
		if err != nil {
			ok = false
			l.deviceFailed(d.dev, err)
			l.evict(h, "its device memory could not be read back: "+err.Error())
			return
		}
		if len(bad) == 0 {
			continue
		}
		l.mu.Lock()
		h.damaged = true
		l.mu.Unlock()
		l.logf("residency: %s is damaged (%v): %d chunks differ from their digests and are filled again", h.model, modelfiles.ErrDamaged, len(bad))
		for _, i := range bad {
			if err := d.refill(i); err != nil {
				ok = false
				l.deviceFailed(d.dev, err)
				l.evict(h, "a damaged chunk could not be repaired: "+err.Error())
				return
			}
		}
		l.mu.Lock()
		h.damaged = false
		l.mu.Unlock()
		l.logf("residency: %s is repaired: %d chunks were filled again and proved", h.model, len(bad))
		l.yieldDamaged(h.model, d.lease)
	}
}

// device answers the open device of Options.Card, opening it first.
func (l *Lender) device() (Device, error) {
	l.devMu.Lock()
	defer l.devMu.Unlock()
	if l.dev != nil {
		return l.dev, nil
	}
	d, err := l.opts.OpenDevice()
	if err != nil {
		return nil, err
	}
	l.dev = d
	return d, nil
}

// deviceFailed handles err from dev: a device that takes no more copies
// (ErrDeviceGone) gives up every holding on it and is closed, and the next
// device fill opens the adapter again. Any other error changes nothing.
func (l *Lender) deviceFailed(dev Device, err error) {
	if dev == nil || !errors.Is(err, ErrDeviceGone) {
		return
	}
	l.devMu.Lock()
	current := l.dev == dev
	if current {
		l.dev = nil
	}
	l.devMu.Unlock()
	if !current {
		return
	}
	l.logf("residency: the device takes no more copies: %v; its holdings are given up", err)
	l.mu.Lock()
	var on []*holding
	for _, h := range l.holdings {
		select {
		case <-h.ready:
		default:
			continue
		}
		for _, r := range h.parts {
			if r.device != nil && r.device.dev == dev {
				on = append(on, h)
				break
			}
		}
	}
	l.mu.Unlock()
	for _, h := range on {
		l.evict(h, "its device was lost")
	}
	if cerr := dev.Close(); cerr != nil {
		l.logf("residency: closing the lost device: %v", cerr)
	}
}

// Close gives every holding up and closes the device. Loans in force keep
// their sections until their engines release them.
func (l *Lender) Close() {
	l.mu.Lock()
	l.closed = true
	var all []*holding
	for _, h := range l.holdings {
		all = append(all, h)
	}
	l.mu.Unlock()
	l.cancel()
	for _, h := range all {
		<-h.ready
		l.evict(h, "the lender closed")
	}
	// Every fill has ended, so no proof starts after this wait.
	l.behind.Wait()
	l.devMu.Lock()
	dev := l.dev
	l.dev = nil
	l.devMu.Unlock()
	if dev != nil {
		if err := dev.Close(); err != nil {
			l.logf("residency: closing the device: %v", err)
		}
	}
}
