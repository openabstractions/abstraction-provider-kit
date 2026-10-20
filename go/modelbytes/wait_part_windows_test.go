//go:build windows

package modelbytes_test

import (
	"bufio"
	"crypto/rand"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/openabstractions/abstraction-provider-kit/go/modelbytes"
	"github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
	"golang.org/x/sys/windows"
)

// A model is lent to the card in several blocks, each a promised part of the
// role with its own ready pipe. Every generated receiver's wait_part waits
// for every promised part whose role is the key: with the first block filled
// and the second still open it still waits, and it answers 0 when the second
// pipe ends without its byte, or 1 once both bytes came.
func TestWaitPartWaitsForEveryPromisedPartOfTheRole(t *testing.T) {
	for _, r := range receiversOf(t, "wait_part") {
		for _, second := range []string{"ended", "filled"} {
			t.Run(r.name+"/second-"+second, func(t *testing.T) {
				waitTwoBlocks(t, r, second == "filled")
			})
		}
	}
}

// waitTwoBlocks lends r two promised weights parts and fills the first.
// When r names the second pipe, the second is filled or ended without
// its byte.
func waitTwoBlocks(t *testing.T, r loanReceiver, fill bool) {
	lease, err := modelbytes.NewLease()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lease.Close)
	lw, err := lease.Inheritable()
	if err != nil {
		t.Fatal(err)
	}
	// The role's mapping, as every device form has beside its blocks.
	weights := make([]byte, 2<<20)
	rand.Read(weights)
	held, err := fillSection(t, weights).Lend()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(held.End)
	section := inheritable(t, windows.Handle(held.Handle()), 0)
	inherit := []windows.Handle{windows.Handle(lw), section}
	var readyEnds [2]int64
	var filled [2]windows.Handle
	vk := lend2.DeviceHandleVkNt
	backing := lend2.BackingSection
	doc := &lend2.Loan{ID: "loan-blocks", Program: "modelbytes", Object: digestOf(weights), Lease: int64(lw),
		Residence: lend2.ResidenceDevice, Proven: true, Parts: []lend2.Part{{Role: "weights", Digest: digestOf(weights),
			Length: int64(len(weights)), Delivery: lend2.DeliveryMapping, Backing: &backing, Handle: int64(section)}}}
	for i := range 2 {
		ev, err := windows.CreateEvent(nil, 0, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		device := inheritable(t, ev, 0)
		windows.CloseHandle(ev)
		var ready windows.Handle
		if err := windows.CreatePipe(&ready, &filled[i], nil, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if filled[i] != 0 {
				windows.CloseHandle(filled[i])
			}
		})
		readyEnd := inheritable(t, ready, 0)
		windows.CloseHandle(ready)
		readyEnds[i] = int64(readyEnd)
		inherit = append(inherit, device, readyEnd)
		offset := int64(i) << 20
		doc.Parts = append(doc.Parts, lend2.Part{Role: "weights", Digest: digestOf([]byte(fmt.Sprint("block", i))), Length: 1 << 20,
			Delivery: lend2.DeliveryPromise, Device: &vk, Handle: int64(device), Offset: offset, Ready: &readyEnds[i]})
	}

	lines, done := startReceiving(t, r, lend2.EncodeLoan(doc), inherit)
	next := func(want string) {
		t.Helper()
		if !lines.Scan() {
			done()
			t.Fatalf("%s: the receiver ended before %q", r.name, want)
		}
		if got := strings.TrimSpace(lines.Text()); got != want {
			t.Fatalf("%s: %q, want %q", r.name, got, want)
		}
	}
	next(fmt.Sprint("reading ", readyEnds[0]))
	fillBlock(t, &filled[0])
	// With the first block filled and the second still open, the receiver
	// reads the second pipe; it does not answer yet.
	next(fmt.Sprint("reading ", readyEnds[1]))
	want := "wait 0"
	if fill {
		fillBlock(t, &filled[1])
		want = "wait 1"
	} else {
		windows.CloseHandle(filled[1])
		filled[1] = 0
	}
	next(want)
	next("released")
	done()
}

// fillBlock ends a block's fill as the lender does: one byte, then end of
// file.
func fillBlock(t *testing.T, h *windows.Handle) {
	t.Helper()
	var n uint32
	if err := windows.WriteFile(*h, []byte{1}, &n, nil); err != nil || n != 1 {
		t.Fatalf("write the ready byte: %d, %v", n, err)
	}
	windows.CloseHandle(*h)
	*h = 0
}

// startReceiving starts r with doc on an inherited pipe named by its handle
// value, as oa-loan:<N>, and answers its output line by line; done waits for
// its exit.
func startReceiving(t *testing.T, r loanReceiver, doc []byte, inherit []windows.Handle) (*bufio.Scanner, func()) {
	t.Helper()
	var docRead, docWrite windows.Handle
	if err := windows.CreatePipe(&docRead, &docWrite, nil, 0); err != nil {
		t.Fatal(err)
	}
	rh := inheritable(t, docRead, 0)
	windows.CloseHandle(docRead)
	cmd := exec.CommandContext(t.Context(), r.argv[0], append(r.argv[1:], fmt.Sprint(int64(rh)))...)
	cmd.SysProcAttr = &syscall.SysProcAttr{AdditionalInheritedHandles: syshandles(append([]windows.Handle{rh}, inherit...))}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var n uint32
	if err := windows.WriteFile(docWrite, doc, &n, nil); err != nil || int(n) != len(doc) {
		t.Fatalf("write the document: %d of %d, %v", n, len(doc), err)
	}
	windows.CloseHandle(docWrite)
	return bufio.NewScanner(out), func() {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("%s: %v\n%s", r.name, err, stderr.String())
		}
	}
}
