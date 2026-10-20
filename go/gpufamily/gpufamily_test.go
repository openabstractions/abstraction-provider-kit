package gpufamily

import (
	"errors"
	"slices"
	"testing"
)

func TestOfNamesKnownCardsOnce(t *testing.T) {
	got := Of([]string{`PCI\VEN_1002&DEV_1586&SUBSYS_38291043&REV_C1`, `pci\ven_1002&dev_1586`, `PCI\VEN_10DE&DEV_2684`, "bad"})
	if !slices.Equal(got, []string{"gfx1151"}) {
		t.Fatalf("families %v", got)
	}
}

// A build declaring targets launches only where a machine family matches,
// and the refusal is one sentence naming the engine and the family.
func TestCheckRefusesAMismatchWithASentence(t *testing.T) {
	if err := Check("PyTorch", nil, nil); err != nil {
		t.Fatalf("a build without targets: %v", err)
	}
	if err := Check("PyTorch", []string{"gfx1151"}, []string{"gfx1151"}); err != nil {
		t.Fatalf("matching family: %v", err)
	}
	err := Check("PyTorch", []string{"gfx1151"}, []string{"gfx1100"})
	var mismatch *MismatchError
	if !errors.As(err, &mismatch) || mismatch.Engine != "PyTorch" {
		t.Fatalf("mismatch %v", err)
	}
	if want := "PyTorch is built for AMD Strix Halo (gfx1151) graphics, and this computer has none."; err.Error() != want {
		t.Fatalf("refusal %q, want %q", err, want)
	}
	if err := Check("Fixture", []string{"gfx9999"}, nil); err == nil || err.Error() != "Fixture is built for other (gfx9999) graphics, and this computer has none." {
		t.Fatalf("unknown family refusal %v", err)
	}
}
