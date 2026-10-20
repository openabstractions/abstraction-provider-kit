package providerhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	cursorpkg "github.com/openabstractions/abstraction-watch/go/cursor"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/openabstractions/abstraction-inference/go/abstraction/inference/models"
	router "github.com/openabstractions/abstraction-router/go"
)

// modelList serves models@1 from a host's inventory: each model the host
// lists, once for each profile it serves that model for. The version is a
// digest of the whole list, so any change in it is a new version.
type modelList struct {
	host     *router.Host
	profiles []string

	// after is the clock a timed Observe ends on.
	after func(time.Duration) (<-chan time.Time, func())

	mu      sync.Mutex
	changed chan struct{}
}

func newModelList(host *router.Host, profiles []string) *modelList {
	return &modelList{host: host, profiles: profiles, changed: make(chan struct{}), after: timerAfter}
}

func timerAfter(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// modelCall is the list as one call reads it, under that call's context. A
// parked call's Observe has no wait end: it answers on a change or when ctx
// ends.
type modelCall struct {
	*modelList
	ctx    context.Context
	parked bool
}

// forCall serves one models@1 call under ctx.
func (l *modelList) forCall(ctx context.Context) models.Models { return modelCall{modelList: l, ctx: ctx} }

// forParkedCall serves one parked models@1 Observe under ctx.
func (l *modelList) forParkedCall(ctx context.Context) models.Models {
	return modelCall{modelList: l, ctx: ctx, parked: true}
}

// signal wakes every parked Observe.
func (l *modelList) signal() {
	l.mu.Lock()
	close(l.changed)
	l.changed = make(chan struct{})
	l.mu.Unlock()
}

func (l *modelList) wait() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.changed
}

// current reads the host's list and its version.
func (l modelCall) current() ([]models.ServedModel, string, error) {
	names, err := l.host.Inventory(l.ctx)
	if err != nil {
		return nil, "", err
	}
	var out []models.ServedModel
	digest := sha256.New()
	for _, name := range names {
		if !listableModelName(name) {
			slog.Warn("a model name models@1 cannot carry is left out of the list", "host", l.host.Name, "model", name)
			continue
		}
		for _, profile := range l.profiles {
			if l.host.ServesModel(profile, name) {
				out = append(out, models.ServedModel{Modality: profile, Model: name})
				digest.Write([]byte(profile + "\x00" + name + "\x00"))
			}
		}
	}
	return out, hex.EncodeToString(digest.Sum(nil))[:32], nil
}

// modelListCursor is the list's page cursor: the list version and the offset
// of the next page.
var modelListCursor = cursorpkg.Codec{Separator: ":"}

func (l modelCall) List(cursor string, limit int64) (models.ModelList, error) {
	served, version, err := l.current()
	if err != nil {
		return models.ModelList{Outcome: models.ModelListOutcomeUnavailable, Models: []models.ServedModel{}, Reason: "engine:unavailable"}, nil
	}
	start := 0
	if cursor != "" {
		at, ok := modelListCursor.Parse(cursor)
		n, convErr := strconv.Atoi(at.Payload)
		if !ok || !at.Bound(version, "") || convErr != nil || n <= 0 || n > len(served) {
			return models.ModelList{Outcome: models.ModelListOutcomeGap, Models: []models.ServedModel{}}, nil
		}
		start = n
	}
	end := min(len(served), start+int(limit))
	next := ""
	if end < len(served) {
		next = modelListCursor.Encode(cursorpkg.Envelope{Epoch: version, Payload: strconv.Itoa(end)})
	}
	return models.ModelList{Outcome: models.ModelListOutcomeListed, Models: append([]models.ServedModel{}, served[start:end]...), Next: next, Version: version}, nil
}

func (l modelCall) Observe(version string, waitMs int64) (models.ModelListObservation, error) {
	var end <-chan time.Time
	if !l.parked {
		var stop func()
		end, stop = l.after(time.Duration(waitMs) * time.Millisecond)
		defer stop()
	}
	for {
		woken := l.wait()
		_, current, err := l.current()
		if err != nil {
			return models.ModelListObservation{Outcome: models.ModelListObservationOutcomeUnavailable, Reason: "engine:unavailable"}, nil
		}
		if current != version {
			return models.ModelListObservation{Outcome: models.ModelListObservationOutcomeChanged, Version: current}, nil
		}
		select {
		case <-woken:
		case <-end:
			return models.ModelListObservation{Outcome: models.ModelListObservationOutcomeUnchanged, Version: version}, nil
		case <-l.ctx.Done():
			return models.ModelListObservation{Outcome: models.ModelListObservationOutcomeUnchanged, Version: version}, nil
		}
	}
}

// listableModelName reports whether models@1 can carry name: 1 to 256
// bytes with no control character.
func listableModelName(name string) bool {
	if name == "" || len(name) > 256 {
		return false
	}
	for _, c := range name {
		if c < 0x20 || c >= 0x7f && c <= 0x9f {
			return false
		}
	}
	return true
}

// ModelsChanged tells the provider's models@1 readers that the models it can
// serve may have changed; a parked Observe rereads the list.
func (h *Host) ModelsChanged() {
	if h.models != nil {
		h.models.signal()
	}
}
