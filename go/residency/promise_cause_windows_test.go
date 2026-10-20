//go:build windows

package residency

import (
	"fmt"
	storagefiles "github.com/openabstractions/abstraction-storage/go/modelfiles"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
)

// A borrower that takes promise parts but is lent its model once the fill
// ends reads why in one log line: no span record yet, a record of other
// bytes, or an engine that takes no promise.
func TestALoadLentOnceItsFillEndsSaysWhy(t *testing.T) {
	m, records := recordedModel(t)
	rec, ok := records.Lookup(m.weights.Digest)
	if !ok || len(rec.Bindings) == 0 {
		t.Fatalf("the first fill's record %+v names no file", rec)
	}
	rec.Length--
	unbound, err := storagefiles.OpenSpanRecords(filepath.Join(t.TempDir(), "unbound"))
	if err != nil {
		t.Fatal(err)
	}
	if err := unbound.Put(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	empty, err := storagefiles.OpenSpanRecords(filepath.Join(t.TempDir(), "empty"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		records *storagefiles.SpanRecords
		promise bool
		want    string
	}{
		{"a record of other bytes", unbound, true, "its span record is of other bytes"},
		{"no record", empty, true, "no span record of its bytes yet"},
		{"an engine that takes no promise", records, false, "the engine takes no promise parts"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var mu sync.Mutex
			var lines []string
			r := newDeviceRigWith(t, m, func(o *Options) {
				o.Records = c.records
				logf := o.Logf
				o.Logf = func(format string, args ...any) {
					mu.Lock()
					lines = append(lines, fmt.Sprintf(format, args...))
					mu.Unlock()
					logf(format, args...)
				}
			})
			if c.promise {
				got := lendPromise(t, r, m)
				if got.Outcome != lend2.LendOutcomeLent || got.Loan == nil {
					t.Fatalf("Lend = %+v", got)
				}
				for _, p := range got.Loan.Parts {
					if p.Delivery == lend2.DeliveryPromise {
						t.Fatalf("a part was lent while it fills: %+v", p)
					}
				}
			} else {
				r.borrow(t, "engine-lease")
			}
			mu.Lock()
			defer mu.Unlock()
			want := m.model + " is lent once its fill ends: " + c.want
			for _, l := range lines {
				if strings.Contains(l, want) {
					return
				}
			}
			t.Fatalf("no log line %q in\n%s", want, strings.Join(lines, "\n"))
		})
	}
}
