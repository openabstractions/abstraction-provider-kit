package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
)

// RootProfile is the profile of the engine installation at root:
// ProfileName(provider, kind, "") when root is the kind's default root, and
// otherwise the same with a 40-hex label of root's identity, so an isolated
// installation never shares or deletes the person's. An existing
// root is keyed by the file system's own identity, since case folding can
// join two distinct roots; an absent one by its clean path. An empty
// defaultRoot is none.
func RootProfile(provider, kind, root, defaultRoot string) (string, error) {
	key, err := identity.FileKey(root)
	if errors.Is(err, os.ErrNotExist) {
		key = filepath.Clean(root)
	} else if err != nil {
		return "", err
	}
	if defaultRoot != "" {
		if filepath.Clean(root) == filepath.Clean(defaultRoot) {
			return ProfileName(provider, kind, "")
		}
		if same, err := identity.SameFile(root, defaultRoot); err == nil && same {
			return ProfileName(provider, kind, "")
		}
	}
	sum := sha256.Sum256([]byte(key))
	// The 40-hex label fills CreateAppContainerProfile's 64-character limit
	// and leaves a 160-bit root-identity digest.
	return ProfileName(provider, kind, hex.EncodeToString(sum[:])[:40])
}
