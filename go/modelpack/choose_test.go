package modelpack

import (
	"testing"

	wire "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
)

// MODEL-K13: the client fetches an archive a source can serve, then the
// plain file; an unknown kind is passed over, and an entry with no list is
// its plain file.
func TestChooseRepresentation(t *testing.T) {
	const object = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	const archive = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	plain := wire.Representation{Kind: wire.RepresentationKindPlain, Digest: object, Size: 100}
	packed := wire.Representation{Kind: wire.RepresentationKindOAArchive, Digest: archive, Size: 70, Entry: "model.safetensors", Encodings: []string{"exp-huffman-v1"}}
	future := wire.Representation{Kind: wire.RepresentationKind("delta-v9"), Digest: archive, Size: 10}
	e := wire.FitEntry{Digest: object, DownloadBytes: 100, Representations: []wire.Representation{future, plain, packed}}
	if got := ChooseRepresentation(e, func(r wire.Representation) bool { return r.Digest == archive }); got.Kind != wire.RepresentationKindOAArchive {
		t.Fatalf("chose %+v, want the servable archive", got)
	}
	if got := ChooseRepresentation(e, func(wire.Representation) bool { return false }); got.Kind != wire.RepresentationKindPlain || got.Digest != object {
		t.Fatalf("chose %+v, want the plain file", got)
	}
	if got := ChooseRepresentation(e, func(wire.Representation) bool { return true }); got.Kind == future.Kind {
		t.Fatal("chose a representation of an unknown kind")
	}
	if got := ChooseRepresentation(wire.FitEntry{Digest: object, DownloadBytes: 100}, nil); got.Kind != plain.Kind || got.Digest != plain.Digest || got.Size != plain.Size {
		t.Fatalf("an entry with no list chose %+v", got)
	}
}
