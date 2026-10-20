//go:build windows

package enginereceiver

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-identity/listen"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	job "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// OA's llama.cpp engine package (adopters/llamacpp/package) starts from its
// packed build folder with its manifest's arguments on an inherited
// endpoint, and serves preload@1, chat@3 and embed@1 through OA's generated
// Go clients. OA_LLAMACPP_ENGINE_PACKAGE names the packed package folder and
// OA_LLAMACPP_ENGINE_MODEL a GGUF chat model, given as the weights part's
// plain path.
func TestLlamaCppEngineServesPreloadChatAndEmbed(t *testing.T) {
	pkg, model := os.Getenv("OA_LLAMACPP_ENGINE_PACKAGE"), os.Getenv("OA_LLAMACPP_ENGINE_MODEL")
	if pkg == "" || model == "" {
		t.Skip("set OA_LLAMACPP_ENGINE_PACKAGE to a packed llama.cpp-oa package and OA_LLAMACPP_ENGINE_MODEL to a GGUF model")
	}
	data, err := os.ReadFile(filepath.Join(pkg, "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := engine.Decode(data)
	if err != nil {
		t.Fatalf("the packed oa-engine.json: %v", err)
	}
	serves := []string{"abstraction.inference/chat@3", "abstraction.inference/embed@1", "abstraction.inference/preload@1"}
	if m.Binding.Kind != engine.EngineBindingKindOAIPC || m.Binding.Kit == nil || *m.Binding.Kit != engine.KitLlamacpp ||
		!slices.Equal(m.Serves, serves) || len(m.Builds) != 1 {
		t.Fatalf("the packed manifest: %+v", m)
	}
	b := m.Builds[0]
	folder, err := filepath.Abs(filepath.Join(pkg, b.OS+"-"+b.Arch+"-"+b.Backend.String()))
	if err != nil {
		t.Fatal(err)
	}
	var files []programfiles.File
	for _, f := range b.Files {
		files = append(files, programfiles.File{Path: f.Path, Size: f.Size, SHA256: f.SHA256})
	}
	if b.Runtime != nil {
		for _, f := range b.Runtime.Files {
			files = append(files, programfiles.File{Path: f.Path, Size: f.Size, SHA256: f.SHA256})
		}
	}
	if err := programfiles.Verify(context.Background(), m.Name, folder, programfiles.Manifest{Files: files}); err != nil {
		t.Fatalf("the packed build does not match its pins: %v", err)
	}
	var args []string
	for _, group := range m.Arguments {
		for _, word := range group.Words {
			args = append(args, strings.ReplaceAll(word, "{part:weights}", model))
		}
	}
	e := launch(t, filepath.Join(folder, b.Program), args...)
	// The first preload waits for the model to load, and the first embed for
	// its context to be made, within their own budget.
	loading := listen.FrameClient{Endpoint: e.path, Timeout: 2 * time.Minute, Dialer: dialUnix}

	system := "You are a helpful assistant. Answer in one short sentence."
	preload, err := wire.NewPreloaderClient(loading).Preload(wire.Request{Model: "smollm2", Guarantees: []wire.RequestGuarantee{},
		Messages: []wire.Message{{Role: wire.RoleSystem, Parts: []wire.Part{{Kind: wire.PartKindText, Text: system}}}}})
	if err != nil || preload.Outcome != wire.PreloadOutcomeEvaluated || preload.Tokens <= 0 || preload.Host != "llama-oa-engine" {
		t.Fatalf("Preload: %+v, %v; stderr %q", preload, err, e.stderr.String())
	}

	d, err := facade.NewEndpointClient(e.client()).Describe()
	if err != nil || d.Outcome != facade.DescriptionOutcomeDescribed || d.Program != "llama-oa-engine" || len(d.Services) != 3 {
		t.Fatalf("Describe: %+v, %v", d, err)
	}
	for i, contract := range serves {
		if s := d.Services[i]; s.Contract != contract || s.Readiness != facade.ServiceReadinessReady {
			t.Fatalf("service %d: %+v, want %s ready", i, s, contract)
		}
	}

	chat := wire.NewChatV3Client(e.client())
	window, err := chat.GetHistoryWindow()
	if err != nil || window.Outcome != wire.ChatHistoryOutcomeAvailable || window.Window == nil {
		t.Fatalf("GetHistoryWindow: %+v, %v", window, err)
	}
	admission, err := chat.Start(wire.RequestV3{
		Identity: job.RequestIdentity{Key: "k1", HistoryEpoch: window.Window.HistoryEpoch},
		Target:   wire.ChatTarget{Model: "smollm2"},
		Content: wire.ChatContent{
			Messages: []wire.ChatMessage{
				{Role: wire.RoleSystem, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: system}}},
				{Role: wire.RoleUser, Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: "What is the capital of France?"}}}},
			Options:    &wire.ChatOptions{MaxOutput: 24, Temperature: &wire.Temperature{Milli: 0}},
			Guarantees: []wire.ChatGuarantee{}},
	})
	if err != nil || admission.Outcome != wire.ChatStartOutcomeAccepted || admission.Request == "" {
		t.Fatalf("Start: %+v, %v; stderr %q", admission, err, e.stderr.String())
	}
	var text string
	var end *wire.ChatResult
	for cursor := int64(0); end == nil; {
		page, err := chat.Observe(admission.Request, cursor, 64, 65536, 5000)
		if err != nil || page.Outcome != wire.PageOutcomePage || page.Next < cursor {
			t.Fatalf("Observe at %d: %+v, %v; stderr %q", cursor, page, err, e.stderr.String())
		}
		for i, ev := range page.Events {
			if ev.Sequence != cursor+int64(i) {
				t.Fatalf("event %d has sequence %d", cursor+int64(i), ev.Sequence)
			}
			switch {
			case ev.Kind == wire.ChatEventKindPart && ev.Part != nil:
				text += ev.Part.Text
			case ev.Kind == wire.ChatEventKindEnd && ev.End != nil:
				end = ev.End
			}
		}
		cursor = page.Next
	}
	if strings.TrimSpace(text) == "" || end.Outcome != wire.ChatResultOutcomeCompleted || end.FinishReason == nil ||
		(*end.FinishReason != wire.FinishReasonStop && *end.FinishReason != wire.FinishReasonLength) ||
		end.Usage.Input == nil || end.Usage.Output == nil || *end.Usage.Output <= 0 || end.Usage.CacheRead == nil || *end.Usage.CacheRead <= 0 {
		t.Fatalf("reply %q, end %+v", text, end)
	}
	t.Logf("reply %q: %d input tokens, %d reused from the preload, %d output tokens, finish %v",
		text, *end.Usage.Input, *end.Usage.CacheRead, *end.Usage.Output, *end.FinishReason)

	embedded, err := wire.NewEmbedderClient(loading).Embed(wire.EmbedRequest{Model: "smollm2",
		Inputs: []string{"Paris is the capital of France.", "The engine opens no port."}, Guarantees: []wire.RequestGuarantee{}})
	if err != nil || embedded.Outcome != wire.EmbedOutcomeCompleted || len(embedded.Vectors) != 2 || embedded.Dimensions <= 0 || embedded.Usage.Input <= 0 {
		t.Fatalf("Embed: %+v, %v", embedded, err)
	}
	for i, v := range embedded.Vectors {
		raw, err := base64.StdEncoding.DecodeString(v)
		if err != nil || int64(len(raw)) != 4*embedded.Dimensions {
			t.Fatalf("vector %d: %d bytes, %v; want %d", i, len(raw), err, 4*embedded.Dimensions)
		}
	}
	e.noInternetSockets(t)
}
