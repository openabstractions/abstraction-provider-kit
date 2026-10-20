package providerhost

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-inference/go/abstraction/inference/models"
	router "github.com/openabstractions/abstraction-router/go"
)

// models@1 lists the host's reported inventory in pages under one version,
// answers gap for a cursor of an older list, and a parked Observe answers
// changed once the provider signals a new model.
func TestModelListServesTheHostInventory(t *testing.T) {
	var mu sync.Mutex
	names := []string{"a", "b", "c"}
	host, err := router.NewImageEngine("pictures", nil)
	if err != nil {
		t.Fatal(err)
	}
	host.ReportInventory(func(context.Context) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(names), nil
	})
	list := newModelList(host, host.HostProfiles())
	h := &Host{models: list}
	call := list.forCall(t.Context())
	first, _ := call.List("", 2)
	if first.Outcome != models.ModelListOutcomeListed || len(first.Models) != 2 || first.Next == "" || first.Models[0] != (models.ServedModel{Modality: router.ProfileImage, Model: "a"}) {
		t.Fatalf("first page %+v", first)
	}
	second, _ := call.List(first.Next, 2)
	if len(second.Models) != 1 || second.Next != "" || second.Version != first.Version {
		t.Fatalf("second page %+v", second)
	}
	wait := int64(time.Until(deadline(t)) / time.Millisecond / 2)
	observed := make(chan models.ModelListObservation, 1)
	go func() {
		o, _ := call.Observe(first.Version, wait)
		observed <- o
	}()
	mu.Lock()
	names = append(names, "d")
	mu.Unlock()
	h.ModelsChanged()
	if o := <-observed; o.Outcome != models.ModelListObservationOutcomeChanged || o.Version == first.Version {
		t.Fatalf("Observe = %+v", o)
	}
	if gap, _ := call.List(first.Next, 2); gap.Outcome != models.ModelListOutcomeGap {
		t.Fatalf("a cursor of the older list = %+v", gap)
	}
}

func deadline(t *testing.T) time.Time {
	d, ok := t.Deadline()
	if !ok {
		t.Skip("the parked wait takes its limit from the test deadline; run with -timeout")
	}
	return d
}

// A name models@1 cannot carry is left out, and the rest of the list is
// still served.
func TestModelListLeavesOutAnUnlistableName(t *testing.T) {
	host, err := router.NewImageEngine("pictures", nil)
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", 257)
	host.ReportInventory(func(context.Context) ([]string, error) { return []string{"a", long, "b\nc", "d"}, nil })
	list, err := newModelList(host, host.HostProfiles()).forCall(t.Context()).List("", 16)
	if err != nil || list.Outcome != models.ModelListOutcomeListed || len(list.Models) != 2 || list.Models[1].Model != "d" {
		t.Fatalf("List = %+v, %v", list, err)
	}
	models.EncodeModelList(&list)
}
