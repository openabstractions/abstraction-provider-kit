// Command wait_part_go is a Go engine waiting on a promised role
// (wait_part_windows_test.go), the same lines as wait_part_c.c.
package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/openabstractions/abstraction-facade/go-core/handles"
	"github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
)

// naming is the runtime's handle primitives, naming each ready pipe read.
type naming struct{ handles.Ops }

func (n naming) ReadDocument(handle int64, limit int) ([]byte, error) {
	if limit == 1 {
		fmt.Println("reading", handle)
	}
	return n.Ops.ReadDocument(handle, limit)
}

func main() {
	n, err := strconv.ParseInt(os.Args[1], 10, 64)
	if err != nil {
		os.Exit(2)
	}
	got, err := lend2.ReceiveLoan(n, naming{})
	var re *lend2.ReceiveError
	var rf *lend2.Refusal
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
	rc := 0
	switch filled, err := got.WaitPart("weights"); {
	case err != nil:
		rc = -1
	case filled:
		rc = 1
	}
	fmt.Println("wait", rc)
	got.Release()
	fmt.Println("released")
}
