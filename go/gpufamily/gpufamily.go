// Package gpufamily names the graphics families of this computer's display
// adapters, and judges an engine build's declared device targets
// (EngineManifest builds[].targets) against them before a launch.
package gpufamily

import (
	"fmt"
	"slices"
	"strings"
)

// families names the graphics family of each display adapter by its PCI
// vendor and device id. A card missing here belongs to no family, and a
// build that declares targets never launches on it.
var families = map[string]string{
	// Ryzen AI Max (Strix Halo and Gorgon Halo): AMD's display driver INF
	// U0202643 (32.0.31035.1003) names the Radeon 8040S, 8050S, 8060S and
	// 8065S Graphics all under this one device id.
	`PCI\VEN_1002&DEV_1586`: "gfx1151",
}

// names are the graphics families as a person knows them; a raw family code
// never reaches page text.
var names = map[string]string{"gfx1151": "AMD Strix Halo"}

// Of is the families of the given hardware ids, such as
// PCI\VEN_1002&DEV_1586&SUBSYS_38291043&REV_C1, each once, in order.
func Of(hardware []string) []string {
	var out []string
	for _, id := range hardware {
		parts := strings.Split(strings.ToUpper(strings.TrimSpace(id)), "&")
		if len(parts) < 2 {
			continue
		}
		if family, ok := families[parts[0]+"&"+parts[1]]; ok && !slices.Contains(out, family) {
			out = append(out, family)
		}
	}
	return out
}

// Machine is this computer's graphics families, read from its display
// adapters' hardware ids (DisplayAdapters).
func Machine() ([]string, error) {
	hardware, err := DisplayAdapters()
	if err != nil {
		return nil, err
	}
	return Of(hardware), nil
}

// Name is family's name for a person, or "other".
func Name(family string) string {
	if name, ok := names[family]; ok {
		return name
	}
	return "other"
}

// fits is whether a build declaring targets runs on a computer with the
// machine families: a build without targets runs on any.
func fits(targets, machine []string) bool {
	if len(targets) == 0 {
		return true
	}
	for _, target := range targets {
		if slices.Contains(machine, target) {
			return true
		}
	}
	return false
}

// Check is nil when a build declaring targets fits the machine families,
// else the refusal a person reads, naming engine.
func Check(engine string, targets, machine []string) error {
	if fits(targets, machine) {
		return nil
	}
	described := make([]string, 0, len(targets))
	for _, target := range targets {
		described = append(described, Name(target)+" ("+target+")")
	}
	return &MismatchError{Engine: engine, Targets: slices.Clone(targets), message: fmt.Sprintf(
		"%s is built for %s graphics, and this computer has none.", engine, strings.Join(described, " or "))}
}

// MismatchError is the refusal of a launch whose build declares device
// targets this computer's graphics lack.
type MismatchError struct {
	Engine  string
	Targets []string
	message string
}

func (e *MismatchError) Error() string { return e.message }
