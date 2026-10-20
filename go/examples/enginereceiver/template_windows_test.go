//go:build windows

package enginereceiver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	wire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	job "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// pack runs the template's pack.py on the built engine and returns the
// package folder and its decoded manifest. The checked-in manifest decodes
// too, and the packed build folder holds exactly the pinned files.
func pack(t *testing.T) (string, *engine.EngineManifest) {
	t.Helper()
	program := templateEngine(t)
	python, err := exec.LookPath("py")
	if err != nil {
		t.Skip("the template's pack.py needs py, the Python launcher")
	}
	source, err := os.ReadFile(filepath.Join(templateFolder(t), "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Decode(source); err != nil {
		t.Fatalf("the checked-in oa-engine.json: %v", err)
	}
	pkg := t.TempDir()
	out, err := exec.Command(python, "-3.12", "-I", filepath.Join(templateFolder(t), "pack.py"), filepath.Dir(program), pkg).CombinedOutput()
	if err != nil {
		t.Fatalf("pack.py: %v\n%s", err, out)
	}
	data, err := os.ReadFile(filepath.Join(pkg, "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := engine.Decode(data)
	if err != nil {
		t.Fatalf("the packed oa-engine.json: %v", err)
	}
	if m.Name != "engine-template" || m.Binding.Kind != engine.EngineBindingKindOAIPC || m.Binding.Kit != nil ||
		!slices.Equal(m.Serves, []string{"abstraction.inference/chat@3", "abstraction.inference/speech@1"}) || len(m.Builds) != 1 || len(m.Parts) != 0 {
		t.Fatalf("the packed manifest: %+v", m)
	}
	b := m.Builds[0]
	var files []programfiles.File
	for _, f := range b.Files {
		files = append(files, programfiles.File{Path: f.Path, Size: f.Size, SHA256: f.SHA256})
	}
	folder := filepath.Join(pkg, b.OS+"-"+b.Arch+"-"+b.Backend.String())
	if err := programfiles.Verify(context.Background(), "engine-template", folder, programfiles.Manifest{Files: files}); err != nil {
		t.Fatalf("the packed build does not match its pins: %v", err)
	}
	return pkg, m
}

// startTemplate packs the template and starts its program as modelhost
// would: from the packed build folder with the manifest's arguments.
func startTemplate(t *testing.T) *launched {
	t.Helper()
	pkg, m := pack(t)
	b := m.Builds[0]
	var args []string
	for _, group := range m.Arguments {
		args = append(args, group.Words...)
	}
	return launch(t, filepath.Join(pkg, b.OS+"-"+b.Arch+"-"+b.Backend.String(), b.Program), args...)
}

// The stand-in describes both contracts as ready on endpoint@1 (IPC-L3),
// and its tree holds no TCP or UDP socket.
func TestTheTemplateDescribesBothContracts(t *testing.T) {
	e := startTemplate(t)
	d, err := facade.NewEndpointClient(e.client()).Describe()
	if err != nil {
		t.Fatalf("Describe: %v; stderr %q", err, e.stderr.String())
	}
	if d.Outcome != facade.DescriptionOutcomeDescribed || d.Program != "engine-template" || len(d.Services) != 2 {
		t.Fatalf("Describe: %+v", d)
	}
	for i, contract := range []string{"abstraction.inference/chat@3", "abstraction.inference/speech@1"} {
		if s := d.Services[i]; s.Contract != contract || s.Readiness != facade.ServiceReadinessReady {
			t.Fatalf("service %d: %+v, want %s ready", i, s, contract)
		}
	}
	e.noInternetSockets(t)
}

// chat@3 Start admits any model and Observe pages its deltas: text parts,
// a block end, usage and a completed end with finish reason stop.
func TestTheTemplateServesChat(t *testing.T) {
	e := startTemplate(t)
	chat := wire.NewChatV3Client(e.client())
	admission, err := chat.Start(wire.RequestV3{
		Identity: job.RequestIdentity{Key: "k1", HistoryEpoch: "e1"},
		Target:   wire.ChatTarget{Model: "any-model"},
		Content: wire.ChatContent{Messages: []wire.ChatMessage{{Role: wire.RoleUser,
			Parts: []wire.ChatInputPart{{Kind: wire.PartKindText, Text: "Say hello."}}}}, Guarantees: []wire.ChatGuarantee{}},
	})
	if err != nil || admission.Outcome != wire.ChatStartOutcomeAccepted || admission.Model != "any-model" || admission.Request == "" {
		t.Fatalf("Start: %+v, %v; stderr %q", admission, err, e.stderr.String())
	}
	var text string
	var end *wire.ChatResult
	for cursor := int64(0); end == nil; {
		page, err := chat.Observe(admission.Request, cursor, 3, 65536, 0)
		if err != nil || page.Outcome != wire.PageOutcomePage || page.Next <= cursor {
			t.Fatalf("Observe at %d: %+v, %v", cursor, page, err)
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
		if page.AtEnd != (end != nil) {
			t.Fatalf("page at %d: at_end %v with end %v", cursor, page.AtEnd, end != nil)
		}
		cursor = page.Next
	}
	if text != "Hello from the engine template." || end.Outcome != wire.ChatResultOutcomeCompleted ||
		end.FinishReason == nil || *end.FinishReason != wire.FinishReasonStop {
		t.Fatalf("reply %q, end %+v", text, end)
	}
	if c, err := chat.Cancel(admission.Request); err != nil || c.Outcome != wire.CancelOutcomeEnded {
		t.Fatalf("Cancel: %+v, %v", c, err)
	}
	if page, err := chat.Observe("chat-none", 0, 8, 65536, 0); err != nil || page.Outcome != wire.PageOutcomeUnknown {
		t.Fatalf("Observe of an unknown request: %+v, %v", page, err)
	}
}

// speech@1 Start and Observe stream WAV audio in chunks of at most 64 KiB,
// then a completed end whose delivery is what the runtime's native speech
// relay checks: the SHA-256, size and media type of the relayed bytes,
// location local.
func TestTheTemplateServesSpeech(t *testing.T) {
	e := startTemplate(t)
	speech := wire.NewSpeechClient(e.client())
	admission, err := speech.Start(wire.SpeechRequest{Model: "any-voice-model", Voice: "af_sky", Text: "Hello from the engine template.", Format: wire.SpeechFormatWav})
	if err != nil || admission.Outcome != wire.StartOutcomeAccepted || admission.Operation == "" {
		t.Fatalf("Start: %+v, %v; stderr %q", admission, err, e.stderr.String())
	}
	var audio []byte
	var end *wire.SpeechReply
	chunks := 0
	for cursor := int64(0); end == nil; {
		page, err := speech.Observe(admission.Operation, cursor, 256, 65536, 0)
		if err != nil || page.Outcome != wire.PageOutcomePage || page.Next <= cursor {
			t.Fatalf("Observe at %d: %+v, %v", cursor, page, err)
		}
		for i, d := range page.Deltas {
			if d.Sequence != cursor+int64(i) {
				t.Fatalf("delta %d has sequence %d", cursor+int64(i), d.Sequence)
			}
			switch {
			case d.Kind == wire.DeltaKindAudio && d.Audio != nil:
				if len(d.Audio.Data) == 0 || len(d.Audio.Data) > 65536 || d.Audio.Index != int64(chunks) {
					t.Fatalf("audio chunk %d: index %d, %d bytes", chunks, d.Audio.Index, len(d.Audio.Data))
				}
				audio = append(audio, d.Audio.Data...)
				chunks++
			case d.Kind == wire.DeltaKindEnd && d.SpeechEnd != nil:
				end = d.SpeechEnd
			default:
				t.Fatalf("unexpected delta %+v", d)
			}
		}
		cursor = page.Next
	}
	sum := sha256.Sum256(audio)
	if chunks < 2 || len(audio) < 12 || string(audio[:4]) != "RIFF" || string(audio[8:12]) != "WAVE" {
		t.Fatalf("%d chunks, %d bytes of audio", chunks, len(audio))
	}
	if end.Outcome != wire.ReplyOutcomeCompleted || end.Delivery.Digest != "sha256:"+hex.EncodeToString(sum[:]) ||
		end.Delivery.Size != int64(len(audio)) || end.Delivery.MediaType != "audio/wav" || end.Delivery.Location != "local" ||
		end.Characters != int64(len("Hello from the engine template.")) {
		t.Fatalf("end %+v", end)
	}
	if c, err := speech.Cancel(admission.Operation); err != nil || c.Outcome != wire.CancelOutcomeEnded {
		t.Fatalf("Cancel: %+v, %v", c, err)
	}
	refused, err := speech.Start(wire.SpeechRequest{Model: "m", Voice: "v", Text: "x", Format: wire.SpeechFormatMp3})
	if err != nil || refused.Outcome != wire.StartOutcomeUnsupportedFeature {
		t.Fatalf("an mp3 request: %+v, %v", refused, err)
	}
	e.noInternetSockets(t)
}
