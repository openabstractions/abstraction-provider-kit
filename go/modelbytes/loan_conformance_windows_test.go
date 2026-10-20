//go:build windows

package modelbytes_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/handles"
	"github.com/openabstractions/abstraction-provider-kit/go/modelbytes"
	"github.com/openabstractions/abstraction-provider-kit/go/modelfiles"
	"github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
	"golang.org/x/sys/windows"
)

// The loan conformance suite: every generated receiver (C, C++, Python and
// Go; idl/LANGUAGE.md DEF-A14) over the shared runtime's handle primitives
// (oa_model_bytes.h, oa_model_bytes.py, go-core/handles) receives a Loan
// document through an inherited oa-loan:<N> read handle, as an engine does
// (storage loan.thrift; rulings 2026-11-23 A4). Each case's child answers
// "part <role> <length> <first 16> <last 16>" per mapped part and
// "released", or "refused <word>".

type loanReceiver struct {
	name string
	argv []string // the handle value is appended
}

func loanReceivers(t *testing.T) []loanReceiver {
	t.Helper()
	return receiversOf(t, "loan")
}

// receiversOf builds testdata/<stem>_c.c, <stem>_cpp.cpp and <stem>_go, and
// names <stem>_py.py: one engine per generated receiver.
func receiversOf(t *testing.T, stem string) []loanReceiver {
	t.Helper()
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	storage := filepath.Join(here, "..", "..", "..", "abstraction-storage")
	rights := filepath.Join(here, "..", "..", "..", "abstraction-rights")
	dir := t.TempDir()
	var out []loanReceiver
	build := func(name string, argv ...string) string {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = dir
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build the %s loan receiver: %v\n%s", name, err, b)
		}
		return filepath.Join(dir, name+".exe")
	}
	if gcc, err := exec.LookPath("gcc"); err == nil {
		out = append(out, loanReceiver{"c", []string{build("c", gcc, "-std=c99", "-Wall", "-Wextra", "-Werror", "-O1",
			"-I", here, "-I", filepath.Join(storage, "c"), "-I", filepath.Join(rights, "c"), "-o", filepath.Join(dir, "c.exe"), filepath.Join(here, "testdata", stem+"_c.c"))}})
	} else {
		t.Log("no gcc: the C loan receiver is not run")
	}
	if gxx, err := exec.LookPath("g++"); err == nil {
		out = append(out, loanReceiver{"cpp", []string{build("cpp", gxx, "-std=c++17", "-Wall", "-Wextra", "-Werror", "-O1",
			"-I", here, "-I", filepath.Join(storage, "cpp"), "-I", filepath.Join(rights, "cpp"), "-o", filepath.Join(dir, "cpp.exe"), filepath.Join(here, "testdata", stem+"_cpp.cpp"))}})
	} else {
		t.Log("no g++: the C++ loan receiver is not run")
	}
	if py := pythonExe(); py != "" {
		out = append(out, loanReceiver{"python", []string{py, "-I", "-B", filepath.Join(here, "testdata", stem+"_py.py"), here, filepath.Join(storage, "py"), filepath.Join(rights, "py")}})
	}
	goExe := filepath.Join(dir, "go.exe")
	cmd := exec.Command("go", "build", "-buildvcs=false", "-o", goExe, "./testdata/"+stem+"_go")
	cmd.Dir = here
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build the Go loan receiver: %v\n%s", err, b)
	}
	out = append(out, loanReceiver{"go", []string{goExe}})
	return out
}

// loanFixture is two sealed sections, a weights part and a projector part.
type loanFixture struct {
	weights, projector []byte
	ws, ps             *modelfiles.Section
}

func fillSection(t *testing.T, data []byte) *modelfiles.Section {
	t.Helper()
	sum := sha256.Sum256(data)
	h := hex.EncodeToString(sum[:])
	store := files{dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(store.dir, h), data, 0o600); err != nil {
		t.Fatal(err)
	}
	ref, _ := store.Find("sha256:" + h)
	s, err := modelfiles.FillRef(context.Background(), nil, store, ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	keep, err := s.Lend()
	if err != nil {
		t.Fatal(err)
	}
	keep.Started()
	t.Cleanup(func() { s.Close(); keep.End() })
	return s
}

func newLoanFixture(t *testing.T) *loanFixture {
	t.Helper()
	w := make([]byte, modelfiles.ChunkSize+12345)
	p := make([]byte, 70001)
	rand.Read(w)
	rand.Read(p)
	return &loanFixture{weights: w, projector: p, ws: fillSection(t, w), ps: fillSection(t, p)}
}

func digestOf(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

// lent is one loan as its lender made it: the document, the handles the
// engine inherits and the lease the lender watches.
type lent struct {
	doc     *loan.Loan
	inherit []windows.Handle
	lease   *modelbytes.Lease
}

// lend makes the document of a good loan of both parts.
func (f *loanFixture) lend(t *testing.T) *lent {
	t.Helper()
	section := func(s *modelfiles.Section) windows.Handle {
		l, err := s.Lend()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.End)
		return inheritable(t, windows.Handle(l.Handle()), 0)
	}
	lease, err := modelbytes.NewLease()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lease.Close)
	lw, err := lease.Inheritable()
	if err != nil {
		t.Fatal(err)
	}
	wh, ph := section(f.ws), section(f.ps)
	b := loan.BackingSection
	doc := &loan.Loan{
		ID: "loan-1", Model: digestOf([]byte("model")), Lease: int64(lw), Residence: loan.ResidenceMemory, Proven: true,
		Parts: []loan.Part{
			{Role: "weights", Digest: digestOf(f.weights), Length: int64(len(f.weights)), Delivery: loan.DeliveryMapping, Backing: &b, Handle: int64(wh)},
			{Role: "projector", Digest: digestOf(f.projector), Length: int64(len(f.projector)), Delivery: loan.DeliveryMapping, Backing: &b, Handle: int64(ph)},
		},
	}
	return &lent{doc: doc, inherit: []windows.Handle{wh, ph, windows.Handle(lw)}, lease: lease}
}

// device adds a device part of role at offset..offset+length; its handle is
// an inheritable event standing in for an exported allocation, which no
// receiver maps (storage STO-N7).
func (l *lent) device(t *testing.T, role string, offset, length int64) {
	t.Helper()
	ev, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(ev)
	h := inheritable(t, ev, 0)
	l.inherit = append(l.inherit, h)
	d := loan.DeviceHandleVkNt
	l.doc.Parts = append(l.doc.Parts, loan.Part{Role: role, Digest: digestOf([]byte(fmt.Sprint(role, offset, length))),
		Length: length, Delivery: loan.DeliveryDevice, Device: &d, Handle: int64(h), Offset: offset})
}

// receive starts r with the document bytes on an inherited pipe named by
// its handle value, as oa-loan:<N>, and answers its lines.
func receive(t *testing.T, r loanReceiver, doc []byte, inherit []windows.Handle) []string {
	t.Helper()
	return receiveNaming(t, r, func(int64) []byte { return doc }, inherit)
}

// receiveNaming is receive for a document made from the pipe's handle value.
func receiveNaming(t *testing.T, r loanReceiver, makeDoc func(rh int64) []byte, inherit []windows.Handle) []string {
	t.Helper()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// rh is closed once the receiver has started, so it takes no cleanup:
	// a second close would hit whatever handle reused its value.
	var rh windows.Handle
	cur := windows.CurrentProcess()
	if err := windows.DuplicateHandle(cur, windows.Handle(pr.Fd()), cur, &rh, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatal(err)
	}
	pr.Close()
	doc := makeDoc(int64(rh))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.argv[0], append(r.argv[1:], fmt.Sprint(int64(rh)))...)
	cmd.SysProcAttr = &syscall.SysProcAttr{AdditionalInheritedHandles: syshandles(append([]windows.Handle{rh}, inherit...))}
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The lender keeps none of the engine's ends once it has started.
	windows.CloseHandle(rh)
	go func() {
		//unchecked: a receiver that stops reading early refuses the document
		pw.Write(doc)
		pw.Close()
	}()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%s: %v\n%s", r.name, err, out.String())
	}
	return strings.Split(strings.TrimSpace(strings.ReplaceAll(out.String(), "\r\n", "\n")), "\n")
}

func partLine(role string, b []byte) string {
	k := min(16, len(b))
	return fmt.Sprintf("part %s %d %x %x", role, len(b), b[:k], b[len(b)-k:])
}

func TestLoanConformance(t *testing.T) {
	f := newLoanFixture(t)
	for _, r := range loanReceivers(t) {
		t.Run(r.name, func(t *testing.T) {
			t.Run("receive", func(t *testing.T) {
				l := f.lend(t)
				lines := receive(t, r, loan.Encode(l.doc), l.inherit)
				l.lease.Lent()
				want := []string{partLine("weights", f.weights), partLine("projector", f.projector), "released"}
				if strings.Join(lines, "\n") != strings.Join(want, "\n") {
					t.Fatalf("receiver answered %q, want %q", lines, want)
				}
				waitLease(t, l.lease)
			})
			t.Run("receive with device parts", func(t *testing.T) {
				if r.name == "python" {
					// testdata/loan_py.py releases the view mapped(role)
					// answers after printing it, so a second part of the
					// same role reads a released memoryview.
					t.Skip("loan_py.py prints each role's region once per part and releases it after the first")
				}
				l := f.lend(t)
				w := int64(len(f.weights))
				l.device(t, "weights", 0, 4096)
				l.device(t, "weights", 8192, w-8192)
				lines := receive(t, r, loan.Encode(l.doc), l.inherit)
				l.lease.Lent()
				// The engines print the region of each part's role, once per
				// part; device parts map nothing of their own.
				wl, pl := partLine("weights", f.weights), partLine("projector", f.projector)
				want := []string{wl, pl, wl, wl, "released"}
				if strings.Join(lines, "\n") != strings.Join(want, "\n") {
					t.Fatalf("receiver answered %q, want %q", lines, want)
				}
				waitLease(t, l.lease)
			})
			refused := func(name, want string, edit func(t *testing.T, l *lent) []byte) {
				t.Run(name, func(t *testing.T) {
					l := f.lend(t)
					doc := edit(t, l)
					lines := receive(t, r, doc, l.inherit)
					l.lease.Lent()
					if len(lines) != 1 || lines[0] != "refused "+want {
						t.Fatalf("receiver answered %q, want refused %s", lines, want)
					}
					if want != "wrong_type" && want != "document" {
						// A refusal after the decode closes every handle the
						// document names: the lender sees the loan end.
						waitLease(t, l.lease)
					}
				})
			}
			enc := func(l *lent) []byte { return loan.Encode(l.doc) }
			refused("truncated", "wrong_type", func(t *testing.T, l *lent) []byte { return []byte("{\"id\":") })
			refused("longer than 64 KiB", "document", func(t *testing.T, l *lent) []byte {
				return append(enc(l), make([]byte, 64<<10)...)
			})
			refused("writable part", "writable", func(t *testing.T, l *lent) []byte { l.doc.Parts[1].Writable = true; return enc(l) })
			refused("no backing", "kind_absent", func(t *testing.T, l *lent) []byte { l.doc.Parts[1].Backing = nil; return enc(l) })
			refused("offset overflow", "overflow", func(t *testing.T, l *lent) []byte {
				l.doc.Parts[0].Offset = 1<<63 - 10
				return enc(l)
			})
			refused("repeated role", "duplicate", func(t *testing.T, l *lent) []byte { l.doc.Parts[1].Role = "weights"; return enc(l) })
			refused("length past the section", "size", func(t *testing.T, l *lent) []byte {
				l.doc.Parts[1].Length = 1 << 30
				return enc(l)
			})
			refused("memfd on Windows", "handle", func(t *testing.T, l *lent) []byte {
				b := loan.BackingMemfd
				l.doc.Parts[0].Backing = &b
				return enc(l)
			})
			refused("a file handle named section", "handle", func(t *testing.T, l *lent) []byte {
				p := filepath.Join(t.TempDir(), "plain")
				if err := os.WriteFile(p, f.projector, 0o600); err != nil {
					t.Fatal(err)
				}
				fh, err := windows.CreateFile(windows.StringToUTF16Ptr(p), windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer windows.CloseHandle(fh)
				h := inheritable(t, fh, 0)
				l.inherit = append(l.inherit, h)
				l.doc.Parts[1].Handle = int64(h)
				return enc(l)
			})
			refused("a writable section handle", "writable", func(t *testing.T, l *lent) []byte {
				raw, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_READWRITE|0x08000000, 0, 1<<20, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer windows.CloseHandle(raw)
				h := inheritable(t, raw, 0)
				l.inherit = append(l.inherit, h)
				l.doc.Parts[1].Handle, l.doc.Parts[1].Length = int64(h), 1024
				return enc(l)
			})
			refused("an unsealed read-only section", "writable", func(t *testing.T, l *lent) []byte {
				raw, err := windows.CreateFileMapping(windows.InvalidHandle, nil, windows.PAGE_READWRITE|0x08000000, 0, 1<<20, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer windows.CloseHandle(raw)
				h := inheritable(t, raw, 0x5)
				l.inherit = append(l.inherit, h)
				l.doc.Parts[1].Handle, l.doc.Parts[1].Length = int64(h), 1024
				return enc(l)
			})
			// device_span (storage STO-N7; architect ruling 2026-11-24, 4b).
			refused("device parts that overlap", "bad_value", func(t *testing.T, l *lent) []byte {
				l.device(t, "weights", 0, 4096)
				l.device(t, "weights", 4095, 4096)
				return enc(l)
			})
			refused("device parts that descend", "bad_value", func(t *testing.T, l *lent) []byte {
				l.device(t, "weights", 8192, 4096)
				l.device(t, "weights", 0, 4096)
				return enc(l)
			})
			refused("a device part past its mapping", "bad_value", func(t *testing.T, l *lent) []byte {
				l.device(t, "weights", 4096, int64(len(f.weights))-4095)
				return enc(l)
			})
			refused("a device part with no mapping of its role", "bad_value", func(t *testing.T, l *lent) []byte {
				l.device(t, "template", 0, 16)
				return enc(l)
			})
			refused("a handle the engine never received", "handle", func(t *testing.T, l *lent) []byte {
				l.doc.Parts[1].Handle = 8388592
				return enc(l)
			})
			// Windows ignores a HANDLE value's two low bits: h|1 to h|3 name
			// h. A receiver that took such a value would map through it, and
			// a document naming one handle by two values would have it closed
			// twice, the second time whatever handle reused the value.
			refused("a part named by a low-bit alias of its handle", "handle", func(t *testing.T, l *lent) []byte {
				l.doc.Parts[1].Handle |= 1
				return enc(l)
			})
			refused("the lease named by an alias of a part's handle", "handle", func(t *testing.T, l *lent) []byte {
				l.doc.Lease = l.doc.Parts[0].Handle | 2
				return enc(l)
			})
		})
	}
}

// The recording receivers wrap the shared runtime's primitives and print
// "touch <h>" before each no_inherit, map_readonly and close, then the
// receiver's answer, so a case sees every handle value a receiver acts on
// after read_document closed the document handle.
const recordingC = `#define OA_MODEL_BYTES_IMPLEMENTATION
#include "oa_model_bytes.h"
#define ABSTRACTION_RIGHTS_API_IMPLEMENTATION
#define ABSTRACTION_STORAGE_LOAN_IMPLEMENTATION
#include "abstraction/storage/loan/rec.h"

#include <stdio.h>
#include <stdlib.h>

static const oa_handle_ops *real;

static int no_inherit(int64_t h) {
    printf("touch %lld\n", (long long)h);
    return real->no_inherit(h);
}

static int map_readonly(int64_t h, const char *kind, uint64_t offset, uint64_t length, oa_handle_view *out) {
    printf("touch %lld\n", (long long)h);
    return real->map_readonly(h, kind, offset, length, out);
}

static void close_handle(int64_t h) {
    printf("touch %lld\n", (long long)h);
    real->close(h);
}

int main(int argc, char **argv) {
    abstraction_storage_loan_received_loan got;
    oa_handle_ops ops;
    int rc;
    if (argc != 2) return 2;
    real = oa_handles_ops();
    ops = *real;
    ops.no_inherit = no_inherit;
    ops.map_readonly = map_readonly;
    ops.close = close_handle;
    rc = abstraction_storage_loan_receive_loan(strtoll(argv[1], NULL, 10), &ops, &got);
    if (rc != 0) {
        printf("refused %s\n", abstraction_storage_loan_word(rc));
        return 0;
    }
    abstraction_storage_loan_received_loan_release(&got);
    printf("released\n");
    return 0;
}
`

const recordingCpp = `#define OA_MODEL_BYTES_IMPLEMENTATION
#include "oa_model_bytes.h"
#include "abstraction/storage/loan/rec.h"

#include <cstdio>
#include <cstdlib>

namespace loan = abstraction::storage::loan;

static const oa_handle_ops* real;

static int no_inherit(std::int64_t h) {
    std::printf("touch %lld\n", static_cast<long long>(h));
    return real->no_inherit(h);
}

static int map_readonly(std::int64_t h, const char* kind, std::uint64_t offset, std::uint64_t length, oa_handle_view* out) {
    std::printf("touch %lld\n", static_cast<long long>(h));
    return real->map_readonly(h, kind, offset, length, out);
}

static void close_handle(std::int64_t h) {
    std::printf("touch %lld\n", static_cast<long long>(h));
    real->close(h);
}

int main(int argc, char** argv) {
    if (argc != 2) return 2;
    real = oa_handles_ops();
    oa_handle_ops ops = *real;
    ops.no_inherit = no_inherit;
    ops.map_readonly = map_readonly;
    ops.close = close_handle;
    try {
        loan::ReceivedLoan got = loan::receive_loan(std::strtoll(argv[1], nullptr, 10), ops);
        got.release();
        std::printf("released\n");
    } catch (const loan::ReceiveError& e) {
        std::printf("refused %s\n", e.word);
    } catch (const loan::Refusal& e) {
        std::printf("refused %s\n", e.word);
    }
    return 0;
}
`

const recordingPy = `import sys

sys.path[:0] = sys.argv[1:4]

import oa_model_bytes  # noqa: E402
from abstraction.storage import loan  # noqa: E402

real = oa_model_bytes.HANDLE_OPS


class Recording:
    def read_document(self, h, limit):
        return real.read_document(h, limit)

    def no_inherit(self, h):
        print("touch", h)
        return real.no_inherit(h)

    def map_readonly(self, h, kind, offset, length):
        print("touch", h)
        return real.map_readonly(h, kind, offset, length)

    def close(self, h):
        print("touch", h)
        return real.close(h)


try:
    loan.receive_loan(int(sys.argv[4]), Recording()).release()
    print("released")
except (loan.ReceiveError, loan.Refusal) as e:
    print("refused", e.word)
`

// recordingReceivers builds the C, C++ and Python recording receivers.
func recordingReceivers(t *testing.T) []loanReceiver {
	t.Helper()
	here, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	storage := filepath.Join(here, "..", "..", "..", "abstraction-storage")
	rights := filepath.Join(here, "..", "..", "..", "abstraction-rights")
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var out []loanReceiver
	build := func(name, compiler, std, lang, source string) {
		exe := filepath.Join(dir, name+".exe")
		cmd := exec.Command(compiler, std, "-Wall", "-Wextra", "-Werror", "-O1",
			"-I", here, "-I", filepath.Join(storage, lang), "-I", filepath.Join(rights, lang), "-o", exe, write(name+"."+lang, source))
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build the %s recording receiver: %v\n%s", name, err, b)
		}
		out = append(out, loanReceiver{name, []string{exe}})
	}
	if gcc, err := exec.LookPath("gcc"); err == nil {
		build("c", gcc, "-std=c99", "c", recordingC)
	} else {
		t.Log("no gcc: the C recording receiver is not run")
	}
	if gxx, err := exec.LookPath("g++"); err == nil {
		build("cpp", gxx, "-std=c++17", "cpp", recordingCpp)
	} else {
		t.Log("no g++: the C++ recording receiver is not run")
	}
	if py := pythonExe(); py != "" {
		out = append(out, loanReceiver{"python", []string{py, "-I", "-B", write("recording.py", recordingPy), here, filepath.Join(storage, "py"), filepath.Join(rights, "py")}})
	}
	return out
}

// recordingOps is the Go recording receiver's primitives.
type recordingOps struct {
	handles.Ops
	touched *[]int64
}

func (o recordingOps) NoInherit(h int64) error {
	*o.touched = append(*o.touched, h)
	return o.Ops.NoInherit(h)
}

func (o recordingOps) MapReadonly(h int64, kind string, offset, length int64) (loan.HandleView, error) {
	*o.touched = append(*o.touched, h)
	return o.Ops.MapReadonly(h, kind, offset, length)
}

func (o recordingOps) Close(h int64) {
	*o.touched = append(*o.touched, h)
	o.Ops.Close(h)
}

// TestLoanDocumentHandleNamedAgain: read_document closes the document
// handle, so acting on its value later would act on whatever handle reused
// it. A document naming that value, as its lease or as a part's handle, is
// refused with handle, every other handle it names is closed, and no
// receiver touches the value again.
func TestLoanDocumentHandleNamedAgain(t *testing.T) {
	f := newLoanFixture(t)
	cases := []struct {
		name string
		edit func(d *loan.Loan, rh int64)
	}{
		{"the lease", func(d *loan.Loan, rh int64) { d.Lease = rh }},
		{"a part", func(d *loan.Loan, rh int64) { d.Parts[1].Handle = rh }},
	}
	for _, r := range recordingReceivers(t) {
		t.Run(r.name, func(t *testing.T) {
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					l := f.lend(t)
					var rh int64
					lines := receiveNaming(t, r, func(n int64) []byte { rh = n; c.edit(l.doc, n); return loan.Encode(l.doc) }, l.inherit)
					l.lease.Lent()
					if len(lines) == 0 || lines[len(lines)-1] != "refused handle" {
						t.Fatalf("receiver answered %q, want refused handle", lines)
					}
					for _, line := range lines {
						if line == fmt.Sprintf("touch %d", rh) {
							t.Fatalf("the receiver acted on the closed document handle %d: %q", rh, lines)
						}
					}
					// In the part case the receiver closes the lease; in the
					// lease case the receiver exits holding it.
					waitLease(t, l.lease)
				})
			}
		})
	}
	// The Go receiver runs in this process, over handles it alone owns.
	t.Run("go", func(t *testing.T) {
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				cur := windows.CurrentProcess()
				pr, pw, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				var dup windows.Handle
				if err := windows.DuplicateHandle(cur, windows.Handle(pr.Fd()), cur, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
					t.Fatal(err)
				}
				pr.Close()
				rh := int64(dup)
				var others []int64
				for range 3 {
					ev, err := windows.CreateEvent(nil, 0, 0, nil)
					if err != nil {
						t.Fatal(err)
					}
					others = append(others, int64(ev))
				}
				d := f.lend(t).doc
				d.Parts[0].Handle, d.Parts[1].Handle, d.Lease = others[0], others[1], others[2]
				c.edit(d, rh)
				go func() {
					//unchecked: a receiver that stops reading early refuses the document
					pw.Write(loan.Encode(d))
					pw.Close()
				}()
				var touched []int64
				_, err = loan.ReceiveLoan(rh, recordingOps{touched: &touched})
				var re *loan.ReceiveError
				if !errors.As(err, &re) || re.Word != "handle" {
					t.Fatalf("ReceiveLoan answered %v, want refused handle", err)
				}
				acted := map[int64]bool{}
				for _, h := range touched {
					if h == rh {
						t.Fatalf("the receiver acted on the closed document handle %d: %v", rh, touched)
					}
					acted[h] = true
				}
				for _, h := range []int64{d.Parts[0].Handle, d.Parts[1].Handle, d.Lease} {
					if h != rh && !acted[h] {
						t.Errorf("the receiver left handle %d, which the document names, open: %v", h, touched)
					}
				}
				for _, h := range others {
					if !acted[h] {
						windows.CloseHandle(windows.Handle(h))
					}
				}
			})
		}
	})
}
