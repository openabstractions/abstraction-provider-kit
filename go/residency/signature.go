package residency

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	identity "github.com/openabstractions/abstraction-identity"
)

// borrowerSignatureDetail is the refusal detail of a borrow whose
// borrowing image fails KIT-MR12.
const borrowerSignatureDetail = "borrower signature"

// ownSigner is how this lender's own image is signed, read once per
// EngineProviders, which is once per start. signed carries the
// Authenticode signer a borrower's image must share. byPath is a
// developer build with no signature: its borrower programs are admitted by
// path. A lender with neither admits no borrower, and why says so.
type ownSigner struct {
	signer identity.Code
	signed bool
	byPath bool
	why    string
}

// readOwnSigner verifies the image this process runs, through a handle it
// holds for the verification.
func readOwnSigner() ownSigner {
	self, err := os.Executable()
	if err != nil {
		return ownSigner{why: "residencyd's own image could not be named: " + err.Error()}
	}
	f, err := os.Open(self)
	if err != nil {
		return ownSigner{why: "residencyd's own image could not be opened: " + err.Error()}
	}
	defer f.Close()
	code, proof, err := identity.VerifyHeldFile(f, nil)
	return ownSignerOf(code, proof, err)
}

// ownSignerOf reads the lender's own verification. An image with no
// signature, and a platform without Authenticode, take the path rule; a
// signature Windows accepted, embedded and naming a signer, takes the
// publisher rule; anything else admits no borrower.
func ownSignerOf(code identity.Code, proof identity.Proof, err error) ownSigner {
	switch {
	case errors.Is(err, identity.ErrUnimplemented):
		return ownSigner{byPath: true, why: "this platform verifies no Authenticode signature"}
	case err != nil:
		return ownSigner{why: "residencyd's own signature could not be read: " + err.Error()}
	case proof == identity.ProofUnsigned:
		return ownSigner{byPath: true, why: "residencyd's own image carries no signature"}
	case proof == identity.ProofBound && code.Trusted && !code.Catalog && code.CommonName != "":
		return ownSigner{signer: code, signed: true}
	}
	return ownSigner{why: "residencyd's own signature is not trusted: " + code.Status}
}

// signatureAdmits is KIT-MR12's decision for one borrowing image: an
// embedded signature Windows accepted at ProofBound, whose signer's O, CN,
// C, serialNumber and jurisdiction equal own's, and whose signed
// OriginalFilename is the file name of program, the matching borrower
// program.
func signatureAdmits(own, image identity.Code, proof identity.Proof, program string) bool {
	if proof != identity.ProofBound || !image.Trusted || image.Catalog || image.CommonName == "" {
		return false
	}
	if image.Organization != own.Organization || image.CommonName != own.CommonName || image.Country != own.Country ||
		image.SerialNumber != own.SerialNumber || image.Jurisdiction != own.Jurisdiction {
		return false
	}
	return image.OriginalName != "" && identity.SamePathName(image.OriginalName, filepath.Base(program))
}

// borrowerImage is one Borrow's borrowing process as the Host opened it,
// carried in the call's context to EngineProviders' decision. refused
// records a KIT-MR12 refusal, which the Host answers with
// borrowerSignatureDetail.
type borrowerImage struct {
	process *borrower
	logf    func(format string, args ...any)
	refused atomic.Bool
}

type borrowerImageKey struct{}

// withBorrowerImage carries process, which may be nil, to the decision.
func withBorrowerImage(ctx context.Context, process *borrower, logf func(string, ...any)) (context.Context, *borrowerImage) {
	image := &borrowerImage{process: process, logf: logf}
	return context.WithValue(ctx, borrowerImageKey{}, image), image
}

func borrowerImageOf(ctx context.Context) *borrowerImage {
	image, _ := ctx.Value(borrowerImageKey{}).(*borrowerImage)
	return image
}

func (b *borrowerImage) log(format string, args ...any) {
	if b != nil && b.logf != nil {
		b.logf(format, args...)
	}
}

// imageVerdict is one verification of a borrowing image.
type imageVerdict struct {
	code  identity.Code
	proof identity.Proof
}

// imageVerdictLimit bounds the remembered verdicts; a full table starts
// again.
const imageVerdictLimit = 64

// imageVerdicts remembers verdicts by the held image's FileStamp: its volume
// serial number and file id, size, last-write and change times. A file
// rewritten or replaced has another stamp and is verified again.
type imageVerdicts struct {
	mu      sync.Mutex
	entries map[string]imageVerdict
}

// verify reads the signature of the image b runs, held and bound to the
// process by heldImage. A verdict is remembered only when the stamp read
// before the verification equals the one read after it.
func (v *imageVerdicts) verify(b *borrower) (identity.Code, identity.Proof, error) {
	f, err := b.heldImage()
	if err != nil {
		return identity.Code{}, identity.ProofNone, err
	}
	defer f.Close()
	before, _, err := identity.FileStamp(f)
	if err != nil {
		return identity.Code{}, identity.ProofNone, err
	}
	v.mu.Lock()
	known, ok := v.entries[before]
	v.mu.Unlock()
	if ok {
		return known.code, known.proof, nil
	}
	code, proof, err := identity.VerifyHeldFile(f, nil)
	if err != nil {
		return identity.Code{}, identity.ProofNone, err
	}
	if after, _, err := identity.FileStamp(f); err == nil && after == before {
		v.mu.Lock()
		if v.entries == nil || len(v.entries) >= imageVerdictLimit {
			v.entries = map[string]imageVerdict{}
		}
		v.entries[before] = imageVerdict{code: code, proof: proof}
		v.mu.Unlock()
	}
	return code, proof, nil
}

// signatureRule is KIT-MR12 for one start of the lender.
type signatureRule struct {
	own      ownSigner
	verdicts imageVerdicts
	// logged holds the borrower programs whose path-rule record this start
	// has written.
	logged sync.Map
}

// admit decides the borrowing image of a call from program, a matching
// borrower program. A developer build admits program by path and writes one
// record per program per start naming the path rule.
func (r *signatureRule) admit(ctx context.Context, program string) error {
	image := borrowerImageOf(ctx)
	if r.own.byPath {
		if image != nil && image.logf != nil {
			if _, done := r.logged.LoadOrStore(program, struct{}{}); !done {
				image.logf("residency: borrower program %s is admitted by its path (KIT-MR12 path rule): %s", program, r.own.why)
			}
		}
		return nil
	}
	refuse := func(why string) error {
		if image != nil {
			image.refused.Store(true)
		}
		image.log("residency: borrower signature: %s refused: %s", program, why)
		return errors.New("residency: borrower signature: " + why)
	}
	if !r.own.signed {
		return refuse(r.own.why)
	}
	if image == nil || image.process == nil {
		return refuse("the borrowing process could not be reached")
	}
	code, proof, err := r.verdicts.verify(image.process)
	if err != nil {
		return refuse(err.Error())
	}
	if !signatureAdmits(r.own.signer, code, proof, program) {
		return refuse("its image is not signed by residencyd's publisher as " + filepath.Base(program) + " (" + code.Status + ")")
	}
	return nil
}
