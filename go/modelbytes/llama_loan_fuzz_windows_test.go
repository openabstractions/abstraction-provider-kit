//go:build windows

package modelbytes_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/openabstractions/abstraction-provider-kit/go/engineproc"
	"github.com/openabstractions/abstraction-provider-kit/go/modelbytes"
	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	loan "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
	"golang.org/x/sys/windows"
)

// TestLlamaServerLoanFuzz starts OA's llama-server build (adopters/llamacpp)
// with --model oa-loan:<N> through supervision's handle list, as modelhost
// launches it (host/loan_windows.go), and feeds it malformed loan documents,
// wrong handle types and weights that are not a valid GGUF. Every refused
// case must end with exit code 1 within its bound: no access violation, no
// abort, no hang. The sealed weights sections keep their digest throughout.
//
// OA_FUZZ_LLAMA_SERVER names llama-server.exe of an OA build alone in its
// folder (a CPU-only copy keeps the GPU idle). OA_FUZZ_MODEL, when set, is a
// small real GGUF: its cases load it from a loan (mmap and --load-mode none) and
// refuse truncated regions of it.
func TestLlamaServerLoanFuzz(t *testing.T) {
	program := os.Getenv("OA_FUZZ_LLAMA_SERVER")
	if program == "" {
		t.Skip("set OA_FUZZ_LLAMA_SERVER to an OA llama-server build")
	}
	z := &loanFuzz{t: t, program: program, sections: map[string]*modelfiles.Section{}}
	for _, c := range z.cases() {
		t.Run(c.name, func(t *testing.T) { z.run(t, c) })
	}
	if model := os.Getenv("OA_FUZZ_MODEL"); model != "" {
		data, err := os.ReadFile(model)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range realModelCases(t, data) {
			t.Run(c.name, func(t *testing.T) { z.run(t, c) })
		}
		if os.Getenv("OA_FUZZ_VULKAN") == "1" {
			for _, c := range devicePartCases(t, data) {
				t.Run(c.name, func(t *testing.T) { z.run(t, c) })
			}
		}
	}
	// No case wrote to a lent region: each sealed section still holds the
	// bytes its digest names.
	for want, s := range z.sections {
		if got := sectionDigest(t, s); got != want {
			t.Errorf("a lent section now hashes %s, filled as %s", got, want)
		}
	}
	t.Logf("%d cases", z.count)
	if path := os.Getenv("OA_FUZZ_OUT"); path != "" {
		if err := os.WriteFile(path, []byte(strings.Join(z.results, "\n")+"\n"), 0o600); err != nil {
			t.Error(err)
		}
	}
}

type fuzzCase struct {
	name string
	// weights are the bytes of the weights section; nil is a small valid
	// GGUF of an architecture llama.cpp does not know.
	weights []byte
	// doc makes the document from the case's handles; nil is the good loan.
	doc func(e *fuzzEnv) []byte
	// arg replaces --model oa-loan:<N>.
	arg func(e *fuzzEnv) string
	// extra engine arguments.
	extra []string
	// want is text the engine's output must hold.
	want string
	// ready: the engine must load the model.
	ready bool
	// holdWriter keeps the document pipe's write end open for that long.
	holdWriter time.Duration
	// bound is how long the engine may run; zero reads 60 s.
	bound time.Duration
}

type loanFuzz struct {
	t        *testing.T
	program  string
	sections map[string]*modelfiles.Section // by digest
	count    int
	results  []string // one line per case: name, outcome
	mu       sync.Mutex
}

// fuzzEnv is one case's handles, all inheritable and inherited.
type fuzzEnv struct {
	t       *testing.T
	rh      int64 // the document pipe's read end
	weights windows.Handle
	wlen    int64
	wdigest string
	lease   windows.Handle
	inherit []windows.Handle
}

// add inherits h too and answers its value.
func (e *fuzzEnv) add(h windows.Handle) int64 {
	e.inherit = append(e.inherit, h)
	return int64(h)
}

// good is the loan the lender would make: weights mapped from the sealed
// section, and the lease.
func (e *fuzzEnv) good() *loan.Loan {
	b := loan.BackingSection
	return &loan.Loan{ID: "loan-fuzz", Object: "fuzz", Program: "llama-server", Lease: int64(e.lease), Residence: loan.ResidenceMemory, Proven: true,
		Parts: []loan.Part{{Role: "weights", Digest: e.wdigest, Length: e.wlen, Delivery: loan.DeliveryMapping, Backing: &b, Handle: int64(e.weights)}}}
}

func (e *fuzzEnv) enc(edit func(l *loan.Loan)) []byte {
	defer func() {
		if r := recover(); r != nil {
			e.t.Fatalf("the Go encoder refuses this edit: %v", r)
		}
	}()
	l := e.good()
	if edit != nil {
		edit(l)
	}
	return loan.Encode(l)
}

// section fills (once per content) a sealed section, as residency does.
func (z *loanFuzz) section(t *testing.T, data []byte) *modelfiles.Section {
	z.mu.Lock()
	defer z.mu.Unlock()
	d := digestOf(data)
	if s, ok := z.sections[d]; ok {
		return s
	}
	s := fillSection(z.t, data)
	z.sections[d] = s
	return s
}

type fuzzOut struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *fuzzOut) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *fuzzOut) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

func (z *loanFuzz) run(t *testing.T, c fuzzCase) {
	z.count++
	weights := c.weights
	if weights == nil {
		weights = unknownArchGGUF()
	}
	s := z.section(t, weights)
	sl, err := s.Lend()
	if err != nil {
		t.Fatal(err)
	}
	defer sl.End()
	lease, err := modelbytes.NewLease()
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	lw, err := lease.Inheritable()
	if err != nil {
		t.Fatal(err)
	}
	e := &fuzzEnv{t: t, weights: inheritable(t, windows.Handle(sl.Handle()), 0), wlen: int64(len(weights)), wdigest: digestOf(weights), lease: windows.Handle(lw)}
	e.inherit = []windows.Handle{e.weights, e.lease}

	var r, w windows.Handle
	if err := windows.CreatePipe(&r, &w, nil, 0); err != nil {
		t.Fatal(err)
	}
	if err := windows.SetHandleInformation(r, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		t.Fatal(err)
	}
	e.rh = int64(r)
	var doc []byte
	if c.doc != nil {
		doc = c.doc(e)
	} else {
		doc = e.enc(nil)
	}
	arg := fmt.Sprintf("oa-loan:%d", r)
	if c.arg != nil {
		arg = c.arg(e)
	}
	inherit := []uintptr{uintptr(r)}
	seen := map[windows.Handle]bool{r: true}
	for _, h := range e.inherit {
		if !seen[h] {
			seen[h] = true
			inherit = append(inherit, uintptr(h))
		}
	}
	port, err := engineproc.FreePort()
	if err != nil {
		t.Fatal(err)
	}
	args := append([]string{"--model", arg, "--host", "127.0.0.1", "--port", fmt.Sprint(port), "--no-webui",
		"--device", "none", "-ngl", "0", "--ctx-size", "512", "--parallel", "1"}, c.extra...)
	out := &fuzzOut{}
	exited := make(chan engineproc.Exit, 1)
	start := time.Now()
	p, err := engineproc.Start(engineproc.Spec{Program: z.program, Args: args, Env: []string{"SystemRoot=" + os.Getenv("SystemRoot")},
		Output: out, Inherit: inherit, MemoryLimit: 6 << 30, Engine: "llama-server", Model: c.name,
		Exited: func(x engineproc.Exit) { exited <- x }})
	// The provider keeps none of the engine's ends once it has started.
	//unchecked: this test's copy of the read end
	windows.CloseHandle(r)
	if err != nil {
		//unchecked: the write end of a launch that did not start
		windows.CloseHandle(w)
		t.Fatalf("start: %v", err)
	}
	go func() {
		for rest := doc; len(rest) > 0; {
			var n uint32
			if err := windows.WriteFile(w, rest, &n, nil); err != nil {
				break
			}
			rest = rest[n:]
		}
		if c.holdWriter > 0 {
			time.Sleep(c.holdWriter)
		}
		//unchecked: closing the write end is how the engine sees the document end
		windows.CloseHandle(w)
	}()
	bound := c.bound
	if bound == 0 {
		bound = 60 * time.Second
	}
	if c.ready {
		deadline := time.Now().Add(bound)
		for !strings.Contains(out.String(), "model loaded") {
			select {
			case x := <-exited:
				t.Fatalf("the engine exited (%s, code %#x) before it loaded the model:\n%s", x.How(), x.Code, tail(out.String()))
			case <-time.After(200 * time.Millisecond):
			}
			if time.Now().After(deadline) {
				p.Stop(10 * time.Second)
				t.Fatalf("the engine did not load the model within %s:\n%s", bound, tail(out.String()))
			}
		}
		if c.want != "" && !strings.Contains(out.String(), c.want) {
			t.Errorf("the engine's output lacks %q:\n%s", c.want, tail(out.String()))
		}
		p.Stop(10 * time.Second)
		<-exited
		t.Logf("loaded in %s", time.Since(start).Round(time.Millisecond))
		z.results = append(z.results, fmt.Sprintf("%s\tloaded\t%s", c.name, time.Since(start).Round(time.Millisecond)))
		return
	}
	select {
	case x := <-exited:
		text := out.String()
		if x.Code != 1 || x.Stopped {
			t.Errorf("the engine ended %s (code %#x), want a refusal with exit code 1:\n%s", x.How(), x.Code, tail(text))
		}
		// llama.cpp's logger writes from a worker thread that the process's
		// exit ends (llama.cpp issue 22142): the refusal's own line is
		// mostly lost, so the word is logged when present and checked by
		// the generated receiver's conformance suite.
		t.Logf("exit %d in %s; want %q: %s", x.Code, time.Since(start).Round(time.Millisecond), c.want, refusalLine(text))
		z.results = append(z.results, fmt.Sprintf("%s\texit %#x stopped=%v\t%s\t%s", c.name, x.Code, x.Stopped, time.Since(start).Round(time.Millisecond), refusalLine(text)))
	case <-time.After(bound):
		p.Stop(10 * time.Second)
		<-exited
		t.Errorf("the engine still ran after %s:\n%s", bound, tail(out.String()))
		z.results = append(z.results, fmt.Sprintf("%s\tHUNG past %s", c.name, bound))
	}
}

// refusalLine is the engine's first line naming the refusal.
func refusalLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		l := strings.ToLower(line)
		if strings.Contains(l, "refused") || strings.Contains(l, "error") || strings.Contains(l, "failed") || strings.Contains(l, "not a gguf") {
			return strings.TrimSpace(line)
		}
	}
	return "(no refusal line)"
}

func tail(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) > 25 {
		lines = lines[len(lines)-25:]
	}
	return strings.Join(lines, "\n")
}

// sectionDigest maps s read-only in this process and hashes it.
func sectionDigest(t *testing.T, s *modelfiles.Section) string {
	t.Helper()
	l, err := s.Lend()
	if err != nil {
		t.Fatal(err)
	}
	defer l.End()
	view, err := windows.MapViewOfFile(windows.Handle(l.Handle()), windows.FILE_MAP_READ, 0, 0, uintptr(s.Length()))
	if err != nil {
		t.Fatal(err)
	}
	//unchecked: unmapping this test's own view
	defer windows.UnmapViewOfFile(view)
	// The view's address as a pointer without a uintptr-to-pointer
	// conversion, which vet flags (as residencyd's test reads a section).
	base := *(*unsafe.Pointer)(unsafe.Pointer(&view))
	sum := sha256.Sum256(unsafe.Slice((*byte)(base), int(s.Length())))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// gw writes GGUF fields, little-endian.
type gw struct{ b []byte }

func (w *gw) u16(v uint16) { w.b = binary.LittleEndian.AppendUint16(w.b, v) }
func (w *gw) u32(v uint32) { w.b = binary.LittleEndian.AppendUint32(w.b, v) }
func (w *gw) u64(v uint64) { w.b = binary.LittleEndian.AppendUint64(w.b, v) }
func (w *gw) str(s string) { w.u64(uint64(len(s))); w.b = append(w.b, s...) }

const (
	gU16    = 2
	gU32    = 4
	gString = 8
	gArray  = 9
	gU64    = 10
)

func kvStr(key, value string) func(*gw) {
	return func(w *gw) { w.str(key); w.u32(gString); w.str(value) }
}

func kvU32(key string, v uint32) func(*gw) {
	return func(w *gw) { w.str(key); w.u32(gU32); w.u32(v) }
}

func kvU16(key string, v uint16) func(*gw) {
	return func(w *gw) { w.str(key); w.u32(gU16); w.u16(v) }
}

type gtensor struct {
	name string
	ne   []uint64
	typ  uint32
	off  uint64
}

func buildGGUF(version uint32, nT, nKV uint64, kvs []func(*gw), ts []gtensor, align int, data []byte) []byte {
	w := &gw{b: []byte("GGUF")}
	w.u32(version)
	w.u64(nT)
	w.u64(nKV)
	for _, kv := range kvs {
		kv(w)
	}
	for _, t := range ts {
		w.str(t.name)
		w.u32(uint32(len(t.ne)))
		for _, n := range t.ne {
			w.u64(n)
		}
		w.u32(t.typ)
		w.u64(t.off)
	}
	for align > 0 && len(w.b)%align != 0 {
		w.b = append(w.b, 0)
	}
	return append(w.b, data...)
}

var archKV = kvStr("general.architecture", "oafuzz")

// unknownArchGGUF is a well-formed GGUF of one f32 tensor whose
// architecture llama.cpp does not know: the receiver lends it, the loader
// parses it and then refuses it.
func unknownArchGGUF() []byte {
	return buildGGUF(3, 1, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{4}, 0, 0}}, 32, make([]byte, 16))
}

func (z *loanFuzz) cases() []fuzzCase {
	var cs []fuzzCase
	doc := func(name, want string, f func(e *fuzzEnv) []byte) {
		cs = append(cs, fuzzCase{name: name, doc: f, want: want})
	}
	edit := func(name, want string, f func(e *fuzzEnv, l *loan.Loan)) {
		cs = append(cs, fuzzCase{name: name, want: want, doc: func(e *fuzzEnv) []byte { return e.enc(func(l *loan.Loan) { f(e, l) }) }})
	}
	refusedWord := func(word string) string { return "the model loan was refused: " + word }

	// The control: a good loan of a GGUF the loader parses, then refuses for
	// its architecture.
	cs = append(cs, fuzzCase{name: "control unknown architecture", want: "received loan"})

	// Malformed documents.
	doc("empty document", "the model loan was refused", func(e *fuzzEnv) []byte { return nil })
	doc("truncated JSON", refusedWord("wrong_type"), func(e *fuzzEnv) []byte { return []byte(`{"id":`) })
	doc("half a document", "the model loan was refused", func(e *fuzzEnv) []byte { d := e.enc(nil); return d[:len(d)/2] })
	doc("random bytes", "the model loan was refused", func(e *fuzzEnv) []byte { b := make([]byte, 4096); rand.Read(b); return b })
	doc("NUL bytes", "the model loan was refused", func(e *fuzzEnv) []byte { return make([]byte, 1000) })
	doc("longer than 64 KiB", refusedWord("document"), func(e *fuzzEnv) []byte { return append(e.enc(nil), bytes.Repeat([]byte(" "), 64<<10)...) })
	doc("exactly 64 KiB of padding", "the model loan was refused", func(e *fuzzEnv) []byte {
		d := e.enc(nil)
		return append(d, bytes.Repeat([]byte(" "), 65536-len(d))...)
	})
	doc("4 MiB document", refusedWord("document"), func(e *fuzzEnv) []byte { return bytes.Repeat([]byte("["), 4<<20) })
	doc("deep nesting", "the model loan was refused", func(e *fuzzEnv) []byte {
		return []byte(`{"id":"x","model":"x","parts":` + strings.Repeat("[", 20000) + strings.Repeat("]", 20000) + `}`)
	})
	doc("trailing bytes", refusedWord("trailing_bytes"), func(e *fuzzEnv) []byte { return append(e.enc(nil), "{}"...) })
	doc("unknown field", refusedWord("unknown_field"), func(e *fuzzEnv) []byte {
		return bytes.Replace(e.enc(nil), []byte(`{`), []byte(`{"path":"C:\\model.gguf",`), 1)
	})
	doc("duplicate key", "the model loan was refused", func(e *fuzzEnv) []byte {
		return bytes.Replace(e.enc(nil), []byte(`{`), []byte(fmt.Sprintf(`{"lease":%d,`, e.lease)), 1)
	})
	doc("invalid UTF-8 in a string", "the model loan was refused", func(e *fuzzEnv) []byte {
		return bytes.Replace(e.enc(nil), []byte(`"loan-fuzz"`), []byte("\"loan-\xff\xfe\""), 1)
	})
	doc("escaped NUL in the role", "the model loan was refused", func(e *fuzzEnv) []byte {
		return bytes.Replace(e.enc(nil), []byte(`"weights"`), []byte(`"weights\u0000x"`), 1)
	})
	doc("handle past int64", "the model loan was refused", func(e *fuzzEnv) []byte {
		return bytes.Replace(e.enc(nil), []byte(fmt.Sprintf(`"handle": %d`, e.weights)), []byte(`"handle": 99999999999999999999999`), 1)
	})
	doc("handle as a float", "the model loan was refused", func(e *fuzzEnv) []byte {
		return bytes.Replace(e.enc(nil), []byte(fmt.Sprintf(`"handle": %d`, e.weights)), []byte(fmt.Sprintf(`"handle": %d.0`, e.weights)), 1)
	})
	doc("handle as a string", "the model loan was refused", func(e *fuzzEnv) []byte {
		return bytes.Replace(e.enc(nil), []byte(fmt.Sprintf(`"handle": %d`, e.weights)), []byte(fmt.Sprintf(`"handle": "%d"`, e.weights)), 1)
	})
	// Values the Go encoder refuses to write, spelled into its output.
	doc("negative handle", refusedWord("bad_value"), func(e *fuzzEnv) []byte { return setField(e.t, e.enc(nil), "handle", "-4") })
	doc("negative offset", refusedWord("bad_value"), func(e *fuzzEnv) []byte { return setField(e.t, e.enc(nil), "offset", "-4096") })
	doc("zero length", refusedWord("bad_value"), func(e *fuzzEnv) []byte { return setField(e.t, e.enc(nil), "length", "0") })
	doc("negative lease", refusedWord("bad_value"), func(e *fuzzEnv) []byte { return setField(e.t, e.enc(nil), "lease", "-1") })
	doc("digest not sha256", refusedWord("bad_value"), func(e *fuzzEnv) []byte { return setField(e.t, e.enc(nil), "digest", `"md5:00"`) })
	doc("role with a path", refusedWord("bad_value"), func(e *fuzzEnv) []byte { return setField(e.t, e.enc(nil), "role", `"..\\weights"`) })
	doc("no parts", "the model loan was refused", func(e *fuzzEnv) []byte { return setParts(e.t, e.enc(nil), 0) })
	doc("17 parts", "the model loan was refused", func(e *fuzzEnv) []byte { return setParts(e.t, e.enc(nil), 17) })
	doc("16 parts of one handle", "", func(e *fuzzEnv) []byte { return setParts(e.t, e.enc(nil), 16) })

	// Handles the engine does not hold, aliases and the document's own.
	edit("weights handle never received", refusedWord("handle"), func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Handle = 8388592 })
	edit("weights handle zero", refusedWord("handle"), func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Handle = 0 })
	edit("weights handle low-bit alias", refusedWord("handle"), func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Handle |= 1 })
	edit("lease never received", refusedWord("handle"), func(e *fuzzEnv, l *loan.Loan) { l.Lease = 8388592 })
	edit("lease alias of the weights", refusedWord("handle"), func(e *fuzzEnv, l *loan.Loan) { l.Lease = l.Parts[0].Handle | 2 })
	edit("weights named by the document handle", refusedWord("handle"), func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Handle = e.rh })
	edit("lease named by the document handle", refusedWord("handle"), func(e *fuzzEnv, l *loan.Loan) { l.Lease = e.rh })

	// Wrong handle types for a sealed read-only section.
	edit("weights an event", refusedWord("handle"), func(e *fuzzEnv, l *loan.Loan) {
		ev, err := windows.CreateEvent(nil, 0, 0, nil)
		if err != nil {
			e.t.Fatal(err)
		}
		defer windows.CloseHandle(ev)
		l.Parts[0].Handle = e.add(inheritable(e.t, ev, 0))
	})
	edit("weights a pipe", refusedWord("handle"), func(e *fuzzEnv, l *loan.Loan) {
		pr, pw, err := os.Pipe()
		if err != nil {
			e.t.Fatal(err)
		}
		defer pr.Close()
		defer pw.Close()
		l.Parts[0].Handle = e.add(inheritable(e.t, windows.Handle(pr.Fd()), 0))
	})
	edit("weights a writable section", refusedWord("writable"), func(e *fuzzEnv, l *loan.Loan) {
		raw, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_READWRITE|0x08000000, 0, 1<<20, nil)
		if err != nil {
			e.t.Fatal(err)
		}
		defer windows.CloseHandle(raw)
		l.Parts[0].Handle, l.Parts[0].Length = e.add(inheritable(e.t, raw, 0)), 1024
	})
	edit("weights an unsealed read-only section", refusedWord("writable"), func(e *fuzzEnv, l *loan.Loan) {
		raw, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_READWRITE|0x08000000, 0, 1<<20, nil)
		if err != nil {
			e.t.Fatal(err)
		}
		defer windows.CloseHandle(raw)
		l.Parts[0].Handle, l.Parts[0].Length = e.add(inheritable(e.t, raw, 0x5)), 1024
	})
	edit("weights an executable section", "the model loan was refused", func(e *fuzzEnv, l *loan.Loan) {
		raw, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_EXECUTE_READ|0x08000000, 0, 1<<20, nil)
		if err != nil {
			e.t.Fatal(err)
		}
		defer windows.CloseHandle(raw)
		l.Parts[0].Handle, l.Parts[0].Length = e.add(inheritable(e.t, raw, 0x5|0x8)), 1024
	})
	edit("weights a read-only file named section", refusedWord("handle"), func(e *fuzzEnv, l *loan.Loan) {
		l.Parts[0].Handle = e.add(readOnlyFile(e, unknownArchGGUF(), windows.GENERIC_READ))
	})
	edit("weights a writable file named file", refusedWord("writable"), func(e *fuzzEnv, l *loan.Loan) {
		b := loan.BackingFile
		l.Parts[0].Backing = &b
		l.Parts[0].Handle = e.add(readOnlyFile(e, unknownArchGGUF(), windows.GENERIC_READ|windows.GENERIC_WRITE))
	})
	edit("weights the section named file", refusedWord("handle"), func(e *fuzzEnv, l *loan.Loan) {
		b := loan.BackingFile
		l.Parts[0].Backing = &b
	})
	edit("weights named memfd", refusedWord("handle"), func(e *fuzzEnv, l *loan.Loan) {
		b := loan.BackingMemfd
		l.Parts[0].Backing = &b
	})
	edit("weights the lease pipe", refusedWord("handle"), func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Handle = int64(e.lease) })

	// Extents, roles and flags.
	// The section is the object rounded up to 64 KiB of zeros (modelfiles
	// createSection): the receiver bounds a part by the section, and a part
	// past the object inside that padding maps zeros.
	edit("length past the object, inside the section", "", func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Length = e.wlen + 1 })
	edit("length past the section", refusedWord("size"), func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Length = 64<<10 + 1 })
	edit("length far past the section", refusedWord("size"), func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Length = 1 << 40 })
	edit("offset past the section", refusedWord("size"), func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Offset = 64 << 10 })
	edit("offset plus length overflows", refusedWord("overflow"), func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Offset = 1<<63 - 10 })
	edit("offset plus length at int64 max", "the model loan was refused", func(e *fuzzEnv, l *loan.Loan) {
		l.Parts[0].Offset, l.Parts[0].Length = 1<<62, 1<<62
	})
	edit("writable part", refusedWord("writable"), func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Writable = true })
	edit("no backing", refusedWord("kind_absent"), func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Backing = nil })
	edit("duplicate weights role", refusedWord("duplicate"), func(e *fuzzEnv, l *loan.Loan) { l.Parts = append(l.Parts, l.Parts[0]) })
	edit("no weights role", "carries no mapped weights part", func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Role = "projector" })
	edit("weights delivered as a stream", "carries no mapped weights part", func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Delivery, l.Parts[0].Backing = loan.DeliveryStream, nil })
	edit("weights delivered to a device", "the model loan was refused", func(e *fuzzEnv, l *loan.Loan) {
		d := loan.DeviceHandleVkNt
		l.Parts[0].Delivery, l.Parts[0].Device, l.Parts[0].Backing = loan.DeliveryDevice, &d, nil
	})
	edit("weights region one byte short", "", func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Length = e.wlen - 1 })
	edit("weights region from offset 1", "", func(e *fuzzEnv, l *loan.Loan) { l.Parts[0].Offset, l.Parts[0].Length = 1, e.wlen-1 })

	// The oa-loan argument itself.
	argCase := func(name, want string, f func(e *fuzzEnv) string) {
		cs = append(cs, fuzzCase{name: name, arg: f, want: want})
	}
	argCase("argument empty handle", "is not oa-loan:<handle>", func(e *fuzzEnv) string { return "oa-loan:" })
	argCase("argument letters", "is not oa-loan:<handle>", func(e *fuzzEnv) string { return "oa-loan:abc" })
	argCase("argument negative", "is not oa-loan:<handle>", func(e *fuzzEnv) string { return fmt.Sprintf("oa-loan:-%d", e.rh) })
	argCase("argument plus sign", "is not oa-loan:<handle>", func(e *fuzzEnv) string { return fmt.Sprintf("oa-loan:+%d", e.rh) })
	argCase("argument 20 digits", "is not oa-loan:<handle>", func(e *fuzzEnv) string { return "oa-loan:99999999999999999999" })
	argCase("argument past int64", "is not oa-loan:<handle>", func(e *fuzzEnv) string { return "oa-loan:9223372036854775808" })
	argCase("argument trailing text", "is not oa-loan:<handle>", func(e *fuzzEnv) string { return fmt.Sprintf("oa-loan:%dx", e.rh) })
	argCase("argument leading zeros", "", func(e *fuzzEnv) string { return fmt.Sprintf("oa-loan:000%d", e.rh) })
	argCase("argument zero", refusedWord("document"), func(e *fuzzEnv) string { return "oa-loan:0" })
	argCase("argument never received", refusedWord("document"), func(e *fuzzEnv) string { return "oa-loan:8388592" })
	argCase("argument low-bit alias", refusedWord("document"), func(e *fuzzEnv) string { return fmt.Sprintf("oa-loan:%d", e.rh|1) })
	argCase("argument the weights section", refusedWord("document"), func(e *fuzzEnv) string { return fmt.Sprintf("oa-loan:%d", e.weights) })
	argCase("argument the lease write end", refusedWord("document"), func(e *fuzzEnv) string { return fmt.Sprintf("oa-loan:%d", e.lease) })
	argCase("argument an event", refusedWord("document"), func(e *fuzzEnv) string {
		ev, err := windows.CreateEvent(nil, 0, 0, nil)
		if err != nil {
			e.t.Fatal(err)
		}
		defer windows.CloseHandle(ev)
		return fmt.Sprintf("oa-loan:%d", e.add(inheritable(e.t, ev, 0)))
	})
	argCase("argument a large file", refusedWord("document"), func(e *fuzzEnv) string {
		return fmt.Sprintf("oa-loan:%d", e.add(readOnlyFile(e, make([]byte, 1<<20), windows.GENERIC_READ)))
	})
	argCase("argument a small file holding a loan", "", func(e *fuzzEnv) string {
		return fmt.Sprintf("oa-loan:%d", e.add(readOnlyFile(e, e.enc(nil), windows.GENERIC_READ)))
	})
	cs = append(cs, fuzzCase{name: "writer held open 15 s", holdWriter: 15 * time.Second, want: "received loan"})

	// Weights that are no valid GGUF.
	g := func(name, want string, weights []byte) {
		cs = append(cs, fuzzCase{name: "gguf " + name, weights: weights, want: want})
	}
	notGGUF := "the loaned weights are not a GGUF model"
	g("magic only", notGGUF, []byte("GGUF"))
	g("truncated header", notGGUF, buildGGUF(3, 1, 1, nil, nil, 0, nil)[:20])
	g("wrong magic", notGGUF, append([]byte("GGUX"), unknownArchGGUF()[4:]...))
	g("version 0", notGGUF, buildGGUF(0, 1, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{4}, 0, 0}}, 32, make([]byte, 16)))
	g("version 1", notGGUF, buildGGUF(1, 1, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{4}, 0, 0}}, 32, make([]byte, 16)))
	g("version 99", notGGUF, buildGGUF(99, 1, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{4}, 0, 0}}, 32, make([]byte, 16)))
	g("huge tensor count", notGGUF, buildGGUF(3, 1<<62, 1, []func(*gw){archKV}, nil, 32, nil))
	g("tensor count past int64", notGGUF, buildGGUF(3, 1<<63+5, 1, []func(*gw){archKV}, nil, 32, nil))
	g("huge KV count", notGGUF, buildGGUF(3, 0, 1<<62, []func(*gw){archKV}, nil, 32, nil))
	g("huge key length", notGGUF, buildGGUF(3, 0, 1, []func(*gw){func(w *gw) { w.u64(1 << 62); w.b = append(w.b, "general"...) }}, nil, 0, nil))
	g("huge string value length", notGGUF, buildGGUF(3, 0, 1, []func(*gw){func(w *gw) {
		w.str("general.architecture")
		w.u32(gString)
		w.u64(1<<63 - 1)
		w.b = append(w.b, "oafuzz"...)
	}}, nil, 0, nil))
	g("huge array count", notGGUF, buildGGUF(3, 0, 2, []func(*gw){archKV, func(w *gw) {
		w.str("tokenizer.ggml.tokens")
		w.u32(gArray)
		w.u32(gU64)
		w.u64(1 << 61)
	}}, nil, 0, nil))
	g("huge array of strings", notGGUF, buildGGUF(3, 0, 2, []func(*gw){archKV, func(w *gw) {
		w.str("tokenizer.ggml.tokens")
		w.u32(gArray)
		w.u32(gString)
		w.u64(1 << 40)
		w.str("a")
	}}, nil, 0, nil))
	g("nested array", notGGUF, buildGGUF(3, 0, 2, []func(*gw){archKV, func(w *gw) {
		w.str("x")
		w.u32(gArray)
		w.u32(gArray)
		w.u64(1)
		w.u32(gU32)
		w.u64(1)
		w.u32(7)
	}}, nil, 0, nil))
	g("unknown KV type", notGGUF, buildGGUF(3, 0, 2, []func(*gw){archKV, func(w *gw) { w.str("x"); w.u32(99); w.u32(1) }}, nil, 0, nil))
	g("duplicate key", notGGUF, buildGGUF(3, 1, 2, []func(*gw){archKV, archKV}, []gtensor{{"t", []uint64{4}, 0, 0}}, 32, make([]byte, 16)))
	g("tensor of 5 dimensions", notGGUF, buildGGUF(3, 1, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{1, 1, 1, 1, 4}, 0, 0}}, 32, make([]byte, 16)))
	g("tensor of 2^31 dimensions", notGGUF, buildGGUF(3, 1, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{4}, 0, 0}}, 32, make([]byte, 16))[:0:0])
	// Upstream b10825's gguf.cpp skipped its element-count guard when
	// ne0*ne1*ne2*ne3 wrapped to zero (2^40 x 2^40 here) and accepted the
	// tensor with ggml_nbytes 0; oa-native.patch checks for a zero dimension
	// before any product, and the metadata is refused.
	g("tensor element count overflows", notGGUF, buildGGUF(3, 1, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{1 << 40, 1 << 40}, 0, 0}}, 32, make([]byte, 16)))
	g("tensor dimension negative", notGGUF, buildGGUF(3, 1, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{^uint64(0)}, 0, 0}}, 32, make([]byte, 16)))
	g("tensor type unknown", notGGUF, buildGGUF(3, 1, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{4}, 9999, 0}}, 32, make([]byte, 16)))
	g("tensor offset past the region", notGGUF, buildGGUF(3, 1, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{4}, 0, 1 << 40}}, 32, make([]byte, 16)))
	g("tensor offset overflows", notGGUF, buildGGUF(3, 1, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{4}, 0, ^uint64(0) - 31}}, 32, make([]byte, 16)))
	g("tensor offset misaligned", notGGUF, buildGGUF(3, 1, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{4}, 0, 1}}, 32, make([]byte, 48)))
	g("tensor data one byte short", notGGUF, buildGGUF(3, 1, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{4}, 0, 0}}, 32, make([]byte, 15)))
	g("duplicate tensor names", notGGUF, buildGGUF(3, 2, 1, []func(*gw){archKV}, []gtensor{{"t", []uint64{4}, 0, 0}, {"t", []uint64{4}, 0, 32}}, 32, make([]byte, 64)))
	g("alignment zero", notGGUF, buildGGUF(3, 1, 2, []func(*gw){archKV, kvU32("general.alignment", 0)}, []gtensor{{"t", []uint64{4}, 0, 0}}, 32, make([]byte, 16)))
	g("alignment not a power of two", notGGUF, buildGGUF(3, 1, 2, []func(*gw){archKV, kvU32("general.alignment", 3)}, []gtensor{{"t", []uint64{4}, 0, 0}}, 32, make([]byte, 16)))
	g("alignment 2^31", notGGUF, buildGGUF(3, 1, 2, []func(*gw){archKV, kvU32("general.alignment", 1<<31)}, []gtensor{{"t", []uint64{4}, 0, 0}}, 32, make([]byte, 16)))
	g("split count 2", "not 2 splits", buildGGUF(3, 1, 2, []func(*gw){archKV, kvU16("split.count", 2)}, []gtensor{{"t", []uint64{4}, 0, 0}}, 32, make([]byte, 16)))
	g("split count of the wrong type", "", buildGGUF(3, 1, 2, []func(*gw){archKV, kvStr("split.count", "2")}, []gtensor{{"t", []uint64{4}, 0, 0}}, 32, make([]byte, 16)))
	g("architecture llama with no tensors", "", buildGGUF(3, 0, 2, []func(*gw){kvStr("general.architecture", "llama"), kvU32("llama.block_count", 1)}, nil, 32, nil))
	g("architecture of the wrong type", "", buildGGUF(3, 1, 1, []func(*gw){func(w *gw) { w.str("general.architecture"); w.u32(gU32); w.u32(7) }}, []gtensor{{"t", []uint64{4}, 0, 0}}, 32, make([]byte, 16)))
	g("random bytes", notGGUF, func() []byte { b := make([]byte, 1<<16); rand.Read(b); return b }())
	g("GGUF magic then random bytes", notGGUF, func() []byte { b := make([]byte, 1<<16); rand.Read(b); copy(b, "GGUF\x03\x00\x00\x00"); return b }())

	// The "2^31 dimensions" case above needs its own bytes: n_dims is a
	// u32 the writer takes from len(ne).
	for i := range cs {
		if cs[i].name == "gguf tensor of 2^31 dimensions" {
			w := &gw{b: []byte("GGUF")}
			w.u32(3)
			w.u64(1)
			w.u64(1)
			archKV(w)
			w.str("t")
			w.u32(1 << 31)
			w.u64(4)
			cs[i].weights = w.b
		}
	}
	return cs
}

// setField replaces the first value of field in an encoded document.
func setField(t *testing.T, doc []byte, field, value string) []byte {
	re := regexp.MustCompile(`"` + field + `": ?[^,\n}]*`)
	loc := re.FindIndex(doc)
	if loc == nil {
		t.Fatalf("the document has no %s: %s", field, doc)
	}
	return append(append(append([]byte(nil), doc[:loc[0]]...), `"`+field+`": `+value...), doc[loc[1]:]...)
}

// setParts replaces the parts list with n copies of its first part, each
// after the first under its own role.
func setParts(t *testing.T, doc []byte, n int) []byte {
	re := regexp.MustCompile(`"parts": ?\[`)
	loc := re.FindIndex(doc)
	if loc == nil {
		t.Fatalf("the document has no parts: %s", doc)
	}
	open := loc[1]
	end := open + bytes.IndexByte(doc[open:], ']')
	part := strings.TrimSpace(string(doc[open:end]))
	parts := make([]string, 0, n)
	for i := range n {
		p := part
		if i > 0 {
			p = strings.Replace(p, `"weights"`, fmt.Sprintf(`"extra%d"`, i), 1)
		}
		parts = append(parts, p)
	}
	return append(append(append([]byte(nil), doc[:open]...), strings.Join(parts, ",")...), doc[end:]...)
}

// readOnlyFile writes data to a file of the test and answers an inheritable
// handle to it with access.
func readOnlyFile(e *fuzzEnv, data []byte, access uint32) windows.Handle {
	p := e.t.TempDir() + `\weights.bin`
	if err := os.WriteFile(p, data, 0o600); err != nil {
		e.t.Fatal(err)
	}
	fh, err := windows.CreateFile(windows.StringToUTF16Ptr(p), access, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	h := inheritable(e.t, fh, 0)
	//unchecked: the inheritable duplicate stands in for it
	windows.CloseHandle(fh)
	return h
}

// realModelCases lend a real GGUF: whole (mmap and --load-mode none), and regions
// of it the loader must refuse.
func realModelCases(t *testing.T, data []byte) []fuzzCase {
	dataStart, err := ggufDataStart(data)
	if err != nil {
		t.Fatalf("OA_FUZZ_MODEL: %v", err)
	}
	region := func(name, want string, offset, length int64) fuzzCase {
		return fuzzCase{name: "model " + name, weights: data, want: want, doc: func(e *fuzzEnv) []byte {
			return e.enc(func(l *loan.Loan) { l.Parts[0].Offset, l.Parts[0].Length = offset, length })
		}}
	}
	n := int64(len(data))
	// The model 16 bytes into its section: its region starts off ggml's
	// 32-byte boundary, which the engine refuses under every load mode.
	shifted := append(make([]byte, 16), data...)
	misaligned := func(name string, extra ...string) fuzzCase {
		return fuzzCase{name: "model " + name, weights: shifted, want: "32-byte boundary", extra: extra, doc: func(e *fuzzEnv) []byte {
			return e.enc(func(l *loan.Loan) { l.Parts[0].Offset, l.Parts[0].Length, l.Parts[0].Digest = 16, n, digestOf(data) })
		}}
	}
	return []fuzzCase{
		misaligned("whole from section offset 16"),
		misaligned("whole from section offset 16, --load-mode none", "--load-mode", "none"),
		{name: "model whole, mmap", weights: data, ready: true, want: "loading model 'oa-loan:", bound: 5 * time.Minute},
		// A lent model is mapped already: its CPU tensors stay where they lie
		// whatever the load mode, with no copy into a buffer of the engine's.
		{name: "model whole, --load-mode none", weights: data, ready: true, want: "CPU_Mapped model buffer size", extra: []string{"--load-mode", "none", "--log-verbosity", "4"}, bound: 5 * time.Minute},
		// A table read row by row (--lazy-mode on) reads its rows from the
		// lent region; its warm-up batch reads rows ahead there too.
		{name: "model whole, --lazy-mode on", weights: data, ready: true, want: "loading model 'oa-loan:", extra: []string{"--lazy-mode", "on"}, bound: 5 * time.Minute},
		{name: "model whole, --load-mode none --lazy-mode on", weights: data, ready: true, want: "loading model 'oa-loan:", extra: []string{"--load-mode", "none", "--lazy-mode", "on"}, bound: 5 * time.Minute},
		region("half the file", "data is not within the file bounds", 0, n/2),
		region("half the file, --load-mode none", "data is not within the file bounds", 0, n/2),
		region("one byte short", "data is not within the file bounds", 0, n-1),
		region("header and tensor table only", "data is not within the file bounds", 0, int64(dataStart)),
		region("first 4 KiB", "the loaned weights are not a GGUF model", 0, 4096),
		region("from 64 KiB on", "the loaned weights are not a GGUF model", 64<<10, n-64<<10),
	}
}

// devicePartCases lend a real GGUF with one device part over its tensor
// data whose handle is no Vulkan export: a section, the lease pipe, an
// event, a file, a value the engine never received, and a vk_fd part. The
// engine runs on the first Vulkan device with every layer offloaded
// (OA_FUZZ_VULKAN=1, under the GPU lock). Each import fails or is skipped,
// and the engine loads the weights from the mapping (KIT-MB8): no crash, no
// device loss. The engine's allocations stay its own; no case writes.
func devicePartCases(t *testing.T, data []byte) []fuzzCase {
	dataStart, err := ggufDataStart(data)
	if err != nil {
		t.Fatalf("OA_FUZZ_MODEL: %v", err)
	}
	// GGUF data starts on its alignment, 32 unless the file says otherwise;
	// a part that starts on a 4 KiB boundary inside the data holds every
	// tensor after it.
	off := (int64(dataStart) + 4095) &^ 4095
	length := int64(len(data)) - off
	gpu := []string{"--device", "Vulkan0", "-ngl", "99"}
	device := func(name, want string, kind loan.DeviceHandle, handle func(e *fuzzEnv) int64) fuzzCase {
		return fuzzCase{name: "device part " + name, weights: data, ready: true, want: want, extra: gpu, bound: 5 * time.Minute,
			doc: func(e *fuzzEnv) []byte {
				return e.enc(func(l *loan.Loan) {
					k := kind
					l.Residence = loan.ResidenceDevice
					l.Parts = append(l.Parts, loan.Part{Role: "weights", Digest: e.wdigest, Length: length, Delivery: loan.DeliveryDevice,
						Device: &k, Handle: handle(e), Offset: off})
				})
			}}
	}
	notImported := "did not import"
	return []fuzzCase{
		device("the weights section", notImported, loan.DeviceHandleVkNt, func(e *fuzzEnv) int64 { return int64(e.weights) }),
		device("the lease pipe", notImported, loan.DeviceHandleVkNt, func(e *fuzzEnv) int64 { return int64(e.lease) }),
		device("an event", notImported, loan.DeviceHandleVkNt, func(e *fuzzEnv) int64 {
			ev, err := windows.CreateEvent(nil, 0, 0, nil)
			if err != nil {
				e.t.Fatal(err)
			}
			defer windows.CloseHandle(ev)
			return e.add(inheritable(e.t, ev, 0))
		}),
		device("a read-only file", notImported, loan.DeviceHandleVkNt, func(e *fuzzEnv) int64 {
			return e.add(readOnlyFile(e, data[:4096], windows.GENERIC_READ))
		}),
		device("named vk_fd", "loading model 'oa-loan:", loan.DeviceHandleVkFd, func(e *fuzzEnv) int64 { return int64(e.weights) }),
		// The receiver refuses a document naming a handle the engine does
		// not hold, a device part's included.
		refusedDevice(device("never received", "", loan.DeviceHandleVkNt, func(e *fuzzEnv) int64 { return 8388592 })),
	}
}

// refusedDevice is c with the receiver's handle refusal expected.
func refusedDevice(c fuzzCase) fuzzCase {
	c.ready, c.want, c.bound = false, "the model loan was refused: handle", 0
	return c
}

// ggufDataStart reads a GGUF's header and tensor table and answers where
// its tensor data starts (before alignment).
func ggufDataStart(b []byte) (int, error) {
	pos := 0
	need := func(n int) error {
		if n < 0 || pos+n > len(b) {
			return errors.New("truncated GGUF")
		}
		return nil
	}
	u32 := func() (uint32, error) {
		if err := need(4); err != nil {
			return 0, err
		}
		v := binary.LittleEndian.Uint32(b[pos:])
		pos += 4
		return v, nil
	}
	u64 := func() (uint64, error) {
		if err := need(8); err != nil {
			return 0, err
		}
		v := binary.LittleEndian.Uint64(b[pos:])
		pos += 8
		return v, nil
	}
	str := func() error {
		n, err := u64()
		if err != nil {
			return err
		}
		if n > uint64(len(b)) {
			return errors.New("string past the file")
		}
		if err := need(int(n)); err != nil {
			return err
		}
		pos += int(n)
		return nil
	}
	size := map[uint32]int{0: 1, 1: 1, 2: 2, 3: 2, 4: 4, 5: 4, 6: 4, 7: 1, 10: 8, 11: 8, 12: 8}
	var value func(typ uint32) error
	value = func(typ uint32) error {
		if s, ok := size[typ]; ok {
			if err := need(s); err != nil {
				return err
			}
			pos += s
			return nil
		}
		switch typ {
		case gString:
			return str()
		case gArray:
			et, err := u32()
			if err != nil {
				return err
			}
			n, err := u64()
			if err != nil {
				return err
			}
			for i := uint64(0); i < n; i++ {
				if err := value(et); err != nil {
					return err
				}
			}
			return nil
		}
		return fmt.Errorf("GGUF value type %d", typ)
	}
	if err := need(4); err != nil || string(b[:4]) != "GGUF" {
		return 0, errors.New("not a GGUF")
	}
	pos = 4
	if _, err := u32(); err != nil {
		return 0, err
	}
	nT, err := u64()
	if err != nil {
		return 0, err
	}
	nKV, err := u64()
	if err != nil {
		return 0, err
	}
	for i := uint64(0); i < nKV; i++ {
		if err := str(); err != nil {
			return 0, err
		}
		typ, err := u32()
		if err != nil {
			return 0, err
		}
		if err := value(typ); err != nil {
			return 0, err
		}
	}
	for i := uint64(0); i < nT; i++ {
		if err := str(); err != nil {
			return 0, err
		}
		nd, err := u32()
		if err != nil {
			return 0, err
		}
		if err := need(int(nd)*8 + 12); err != nil {
			return 0, err
		}
		pos += int(nd)*8 + 12
	}
	return pos, nil
}
