//go:build windows

package enginereceiver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-identity/listen"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

// OA's sd.cpp engine package (adopters/sdcpp/package) is started as
// modelhost starts it: from its packed build folder with the manifest's
// argument groups, each {part:<role>} expanded to a part's path and the group
// of an absent optional part dropped. It generates one small picture through
// image@1, and the PNG it names is read back through content-reader@1 by its
// digest. OA_SDCPP_PACKAGE names the packed folder; OA_SDCPP_DIFFUSION_MODEL,
// OA_SDCPP_TEXT_ENCODER and OA_SDCPP_VAE name the model set's parts.
func TestTheSdcppEngineServesAPictureThroughContentReader(t *testing.T) {
	pkg := os.Getenv("OA_SDCPP_PACKAGE")
	parts := map[string]string{
		"diffusion_model": os.Getenv("OA_SDCPP_DIFFUSION_MODEL"),
		"text_encoder":    os.Getenv("OA_SDCPP_TEXT_ENCODER"),
		"vae":             os.Getenv("OA_SDCPP_VAE"),
	}
	if pkg == "" || parts["diffusion_model"] == "" || parts["text_encoder"] == "" || parts["vae"] == "" {
		t.Skip("set OA_SDCPP_PACKAGE and OA_SDCPP_DIFFUSION_MODEL, OA_SDCPP_TEXT_ENCODER and OA_SDCPP_VAE")
	}
	data, err := os.ReadFile(filepath.Join(pkg, "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := engine.Decode(data)
	if err != nil {
		t.Fatalf("the packed oa-engine.json: %v", err)
	}
	if m.Binding.Kind != engine.EngineBindingKindOAIPC || m.Binding.Kit == nil || *m.Binding.Kit != engine.KitSdcpp ||
		!slices.Equal(m.Serves, []string{"abstraction.inference/image@1", "abstraction.inference/video@1"}) || len(m.Builds) != 1 {
		t.Fatalf("the packed manifest: %+v", m)
	}
	b := m.Builds[0]
	folder := filepath.Join(pkg, b.OS+"-"+b.Arch+"-"+b.Backend.String())
	var files []programfiles.File
	for _, f := range b.Files {
		files = append(files, programfiles.File{Path: f.Path, Size: f.Size, SHA256: f.SHA256})
	}
	if err := programfiles.Verify(context.Background(), m.Name, folder, programfiles.Manifest{Files: files}); err != nil {
		t.Fatalf("the packed build does not match its pins: %v", err)
	}
	var args []string
	for _, group := range m.Arguments {
		words, absent := slices.Clone(group.Words), false
		for i, w := range words {
			if role, ok := strings.CutPrefix(w, "{part:"); ok {
				path := parts[strings.TrimSuffix(role, "}")]
				absent = absent || path == ""
				words[i] = path
			}
		}
		if !absent {
			args = append(args, words...)
		}
	}
	// The preset of a distilled model at its smallest: two steps, guidance 1.
	args = append(args, "--steps", "2", "--cfg-scale", "1")
	e := launch(t, filepath.Join(folder, b.Program), args...)
	// The model set loads after the engine starts serving; an Observe waits
	// up to 30 s per call, longer than the harness client's frame timeout.
	client := listen.FrameClient{Endpoint: e.path, Timeout: time.Minute, Dialer: dialUnix}

	image := wire.NewImageClient(client)
	admission, err := image.Start(wire.ImageRequest{Model: "flux-2-klein-4b", Mode: wire.ImageModeGenerate,
		Prompt: "a red apple on a white table", Size: "256x256", Count: 1, Guarantees: []wire.RequestGuarantee{}})
	if err != nil || admission.Outcome != wire.StartOutcomeAccepted || admission.Operation == "" {
		t.Fatalf("Start: %+v, %v; stderr %q", admission, err, e.stderr.String())
	}
	var end *wire.ImageReply
	var results []wire.ImageResult
	// The test's own deadline bounds the picture.
	for cursor := int64(0); end == nil; {
		page, err := image.Observe(admission.Operation, cursor, 64, 65536, 30000)
		if err != nil || page.Outcome != wire.PageOutcomePage {
			t.Fatalf("Observe at %d: %+v, %v; stderr %q", cursor, page, err, e.stderr.String())
		}
		for i, d := range page.Deltas {
			if d.Sequence != cursor+int64(i) {
				t.Fatalf("delta %d has sequence %d", cursor+int64(i), d.Sequence)
			}
			switch {
			case d.Kind == wire.DeltaKindImageResult && d.ImageResult != nil:
				results = append(results, *d.ImageResult)
			case d.Kind == wire.DeltaKindEnd && d.ImageEnd != nil:
				end = d.ImageEnd
			case d.Kind != wire.DeltaKindImageProgress:
				t.Fatalf("unexpected delta %+v", d)
			}
		}
		cursor = page.Next
	}
	if end.Outcome != wire.ReplyOutcomeCompleted || end.Images != 1 || len(end.Deliveries) != 1 || len(results) != 1 ||
		results[0].Delivery != end.Deliveries[0] {
		t.Fatalf("end %+v, results %+v; stderr %q", end, results, e.stderr.String())
	}
	delivery := end.Deliveries[0]
	if delivery.MediaType != "image/png" || delivery.Location != "local" || delivery.Size <= 0 {
		t.Fatalf("delivery %+v", delivery)
	}

	reader := content.NewContentReaderClient(client)
	opened, err := reader.Open(delivery.Digest)
	if err != nil || opened.Outcome != content.OpenOutcomeOpened || opened.Resource == nil || opened.Resource.Size != delivery.Size {
		t.Fatalf("Open %s: %+v, %v", delivery.Digest, opened, err)
	}
	var png []byte
	for eof := false; !eof; {
		read, err := reader.Read(opened.Resource.Handle, int64(len(png)), 65536)
		if err != nil || read.Outcome != content.ReadOutcomeData || read.Chunk == nil || read.Chunk.Offset != int64(len(png)) {
			t.Fatalf("Read at %d: %+v, %v", len(png), read, err)
		}
		png = append(png, read.Chunk.Data...)
		eof = read.Chunk.EOF
	}
	if c, err := reader.Close(opened.Resource.Handle); err != nil || c.Outcome != content.CloseOutcomeClosed {
		t.Fatalf("Close: %+v, %v", c, err)
	}
	sum := sha256.Sum256(png)
	if !bytes.HasPrefix(png, []byte("\x89PNG\r\n\x1a\n")) || int64(len(png)) != delivery.Size ||
		delivery.Digest != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatalf("read %d bytes, digest sha256:%x, for delivery %+v", len(png), sum, delivery)
	}
	t.Logf("picture %s, %d bytes", delivery.Digest, len(png))

	// The engine serves only what it holds, and Cancel drops the result.
	other := "sha256:" + strings.Repeat("0", 64)
	if missing, err := reader.Missing([]string{delivery.Digest, other}); err != nil ||
		missing.Outcome != content.MissingOutcomeAnswered || !slices.Equal(missing.Missing, []string{other}) {
		t.Fatalf("Missing: %+v, %v", missing, err)
	}
	if r, err := reader.Open(other); err != nil || r.Outcome != content.OpenOutcomeNotFound {
		t.Fatalf("Open of a digest the engine does not hold: %+v, %v", r, err)
	}
	if c, err := image.Cancel(admission.Operation); err != nil || c.Outcome != wire.CancelOutcomeEnded {
		t.Fatalf("Cancel: %+v, %v", c, err)
	}
	if r, err := reader.Open(delivery.Digest); err != nil || r.Outcome != content.OpenOutcomeNotFound {
		t.Fatalf("Open after Cancel: %+v, %v", r, err)
	}
	e.noInternetSockets(t)
}
