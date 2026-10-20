// Package enginebuild checks and holds an installed engine folder against
// its package's oa-engine.json build: every file the build and its app-local
// runtime list, by path, size and SHA-256, and nothing else. A build whose
// tree is larger than its files list allows names one tree manifest file,
// TreeManifestName, among its files; that file lists the rest of the tree.
// The package projects the build onto the programfiles verifier, which
// every engine shares.
package enginebuild

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// TreeManifestName is the tree manifest's path in the engine folder. It
// holds a JSON object {"files": [{"path", "size", "sha256"}, ...]} listing
// every other file of the tree, with the words of a build's files.
const TreeManifestName = "oa-tree.json"

// maxTreeManifest bounds the tree manifest's size.
const maxTreeManifest = 32 << 20

type treeManifest struct {
	Files []treeFile `json:"files"`
}

type treeFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Files are package files as the programfiles verifier pins them.
func Files(files []engine.PackageFile) []programfiles.File {
	out := make([]programfiles.File, 0, len(files))
	for _, f := range files {
		out = append(out, programfiles.File{Path: f.Path, Size: f.Size, SHA256: f.SHA256})
	}
	return out
}

// Manifest is every file of b installed at root: the build's files, the
// files its tree manifest lists when it names one, then its runtime's. A
// tree manifest is read only when its size and SHA-256 match the build's
// entry for it.
func Manifest(root string, b engine.EngineBuild) (programfiles.Manifest, error) {
	return manifest(b, func(pin engine.PackageFile) ([]byte, error) {
		if pin.Size > maxTreeManifest {
			return nil, fmt.Errorf("enginebuild: the tree manifest is larger than %d bytes", maxTreeManifest)
		}
		f, err := os.Open(filepath.Join(root, TreeManifestName))
		if err != nil {
			return nil, fmt.Errorf("enginebuild: the tree manifest cannot be read: %w", err)
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, pin.Size+1))
		if err != nil {
			return nil, fmt.Errorf("enginebuild: the tree manifest cannot be read: %w", err)
		}
		return data, nil
	})
}

// ManifestWithTree is Manifest for a build not yet installed: tree holds
// the bytes of its tree manifest, nil when the build names none.
func ManifestWithTree(b engine.EngineBuild, tree []byte) (programfiles.Manifest, error) {
	return manifest(b, func(engine.PackageFile) ([]byte, error) {
		if tree == nil {
			return nil, errors.New("enginebuild: the build names a tree manifest the package lacks")
		}
		return tree, nil
	})
}

func manifest(b engine.EngineBuild, readTree func(engine.PackageFile) ([]byte, error)) (programfiles.Manifest, error) {
	if len(b.Files) == 0 {
		return programfiles.Manifest{}, errors.New("enginebuild: the build lists no files")
	}
	files := Files(b.Files)
	for _, f := range b.Files {
		if f.Path != TreeManifestName {
			continue
		}
		data, err := readTree(f)
		if err != nil {
			return programfiles.Manifest{}, err
		}
		listed, err := parseTreeManifest(data, f)
		if err != nil {
			return programfiles.Manifest{}, err
		}
		files = append(files, listed...)
	}
	if r := b.Runtime; r != nil {
		files = append(files, Files(r.Files)...)
	}
	m := programfiles.Manifest{Files: files}
	if err := m.Validate(); err != nil {
		return programfiles.Manifest{}, fmt.Errorf("enginebuild: %w", err)
	}
	return m, nil
}

func parseTreeManifest(data []byte, pin engine.PackageFile) ([]programfiles.File, error) {
	sum := sha256.Sum256(data)
	if int64(len(data)) != pin.Size || hex.EncodeToString(sum[:]) != pin.SHA256 {
		return nil, fmt.Errorf("enginebuild: %w: the tree manifest differs from the build's pin", programfiles.ErrMismatch)
	}
	var tm treeManifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&tm); err != nil || dec.More() {
		return nil, errors.New("enginebuild: the tree manifest is not a files list")
	}
	out := make([]programfiles.File, 0, len(tm.Files))
	for _, t := range tm.Files {
		if t.Path == TreeManifestName {
			return nil, errors.New("enginebuild: the tree manifest lists itself")
		}
		out = append(out, programfiles.File{Path: t.Path, Size: t.Size, SHA256: t.SHA256})
	}
	return out, nil
}

// Tree is b installed at root, labelled name in refusals, with its proof
// record at record, outside root.
func Tree(name, root, record string, b engine.EngineBuild) (programfiles.Tree, error) {
	m, err := Manifest(root, b)
	if err != nil {
		return programfiles.Tree{}, err
	}
	return programfiles.Tree{Name: name, Root: root, Manifest: m, Record: record}, nil
}

// Check proves the folder at root holds exactly b's files through v.
func Check(ctx context.Context, v *programfiles.Verifier, name, root, record string, b engine.EngineBuild) error {
	t, err := Tree(name, root, record, b)
	if err != nil {
		return err
	}
	return v.Check(ctx, t)
}

// Launch proves the folder as Check does and holds its files for a launch.
func Launch(ctx context.Context, v *programfiles.Verifier, name, root, record string, b engine.EngineBuild) (*programfiles.Hold, error) {
	t, err := Tree(name, root, record, b)
	if err != nil {
		return nil, err
	}
	return v.Launch(ctx, t)
}

// LaunchRepairing is Launch through the verifier's repairing proof, which
// writes what it repaired to diagnostics.
func LaunchRepairing(ctx context.Context, v *programfiles.Verifier, name, root, record string, b engine.EngineBuild, diagnostics io.Writer) (*programfiles.Hold, bool, error) {
	t, err := Tree(name, root, record, b)
	if err != nil {
		return nil, false, err
	}
	return v.LaunchRepairing(ctx, t, diagnostics)
}

// CheckRepairing is Check through the verifier's repairing proof.
func CheckRepairing(ctx context.Context, v *programfiles.Verifier, name, root, record string, b engine.EngineBuild, diagnostics io.Writer) (bool, error) {
	t, err := Tree(name, root, record, b)
	if err != nil {
		return false, err
	}
	return v.CheckRepairing(ctx, t, diagnostics)
}
