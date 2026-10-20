// Command loan_go is a Go engine receiving a loan (the loan conformance
// suite, loan_conformance_windows_test.go), the same lines as loan_c.c.
package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/openabstractions/abstraction-facade/go-core/handles"
	"github.com/openabstractions/abstraction-storage/go/abstraction/storage/loan"
)

func main() {
	n, err := strconv.ParseInt(os.Args[1], 10, 64)
	if err != nil {
		os.Exit(2)
	}
	got, err := loan.ReceiveLoan(n, handles.Ops{})
	var re *loan.ReceiveError
	var rf *loan.Refusal
	switch {
	case errors.As(err, &re):
		fmt.Println("refused", re.Word)
		return
	case errors.As(err, &rf):
		fmt.Println("refused", rf.Word)
		return
	case err != nil:
		fmt.Println("error", err)
		os.Exit(1)
	}
	for _, p := range got.Loan.Parts {
		b, ok := got.Mapped(p.Role)
		if !ok {
			continue
		}
		k := min(16, len(b))
		fmt.Printf("part %s %d %x %x\n", p.Role, len(b), b[:k], b[len(b)-k:])
	}
	got.Release()
	fmt.Println("released")
}
