package residency

import (
	"context"
	"strings"
	"testing"

	lend2 "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend2"
)

// Until the security review of lending, Lend refuses a
// non-model object, a caller whose process is unavailable, and link
// deliveries, hard links among them.
func TestLendV2RefusesUntilReview(t *testing.T) {
	model := "sha256:" + strings.Repeat("a", 64)
	l := New(Options{Resolver: staticModels{}, Authorize: permitAll})
	mapping := []lend2.Delivery{lend2.DeliveryMapping}
	for _, tc := range []struct {
		name    string
		c       Caller
		object  string
		accepts []lend2.Delivery
		want    lend2.LendOutcome
	}{
		{"a non-model object", Caller{Program: "p", Process: noProcess{}}, "notes.txt", mapping, lend2.LendOutcomeNotPermitted},
		{"a caller whose process is unavailable", Caller{Program: "p"}, model, mapping, lend2.LendOutcomeNotPermitted},
		{"a link", Caller{Program: "p", Process: noProcess{}}, model, []lend2.Delivery{lend2.DeliveryLink}, lend2.LendOutcomeNoAcceptableDelivery},
	} {
		if got := l.Lend(context.Background(), tc.c, "", tc.object, "engine", tc.accepts, nil, "").Outcome; got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
