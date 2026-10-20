package modelpack

import wire "github.com/openabstractions/abstraction-model/go/abstraction/model/api"

// ChooseRepresentation is the representation of e's one file to fetch or
// load (MODEL-K13): an oa-archive representation fetchable says a source
// can serve, then the plain file. A kind this client does not know is
// passed over. An entry with no plain representation listed, or with none
// at all, answers the plain file by the entry's digest and download size.
func ChooseRepresentation(e wire.FitEntry, fetchable func(wire.Representation) bool) wire.Representation {
	plain := wire.Representation{Kind: wire.RepresentationKindPlain, Digest: e.Digest, Size: e.DownloadBytes}
	for _, r := range e.Representations {
		if r.Kind == wire.RepresentationKindOAArchive && fetchable != nil && fetchable(r) {
			return r
		}
	}
	for _, r := range e.Representations {
		if r.Kind == wire.RepresentationKindPlain && r.Digest == e.Digest {
			return r
		}
	}
	return plain
}
