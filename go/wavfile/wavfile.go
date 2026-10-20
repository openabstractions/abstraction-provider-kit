// Package wavfile forwards to abstraction-inference/go/wavfile, where the WAV
// reader and writer the speech providers and inference share now live.
package wavfile

import inferencewav "github.com/openabstractions/abstraction-inference/go/wavfile"

// Format is inferencewav.Format.
type Format = inferencewav.Format

// ErrFormat is inferencewav.ErrFormat.
var ErrFormat = inferencewav.ErrFormat

const (
	// HeaderBytes is inferencewav.HeaderBytes.
	HeaderBytes = inferencewav.HeaderBytes
	// MinRate is inferencewav.MinRate.
	MinRate = inferencewav.MinRate
	// MaxRate is inferencewav.MaxRate.
	MaxRate = inferencewav.MaxRate
)

var (
	// Header is inferencewav.Header.
	Header = inferencewav.Header
	// Encode is inferencewav.Encode.
	Encode = inferencewav.Encode
	// Decode is inferencewav.Decode.
	Decode = inferencewav.Decode
)
