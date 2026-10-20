package enginechannel_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	chat "github.com/openabstractions/abstraction-inference/go/abstraction/inference/engine"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine/base"
	"github.com/openabstractions/abstraction-provider-kit/go/enginechannel"
	"github.com/openabstractions/abstraction-provider-kit/go/engineproc"
)

// TestGenerateToolCallsStream runs a C++ chat engine on the SDK and reads
// generated calls from generate's out record stream: every count arrives in
// order before the call returns, a caller's end stops an engine that never
// ends the stream, a failed handler ends the call failed after its records,
// a record past one frame fails the call, and an engine without the stream
// lists its calls in Generated.
func TestGenerateToolCallsStream(t *testing.T) {
	program := BuildEngine(t, "testdata/tool_calls.cpp")
	h, err := enginechannel.NewHandoff()
	if err != nil {
		t.Fatal(err)
	}
	p, err := engineproc.Start(engineproc.Spec{Program: program, Env: append(os.Environ(), h.Environment()...), Inherit: h.Inherit(), Engine: "test"})
	if herr := h.Handed(); err != nil || herr != nil {
		t.Fatal(err, herr)
	}
	ch := h.Channel(enginechannel.Options{})
	t.Cleanup(func() {
		//unchecked: the engine's exit below is the check
		_ = ch.Close()
		<-p.Exited()
	})
	ctx := t.Context()
	if _, err := ch.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	client := chat.ChatEngineClient{Channel: ch}
	generate := func(ctx context.Context, model string, n int32, each func(*chat.ToolCall) error) (*chat.Generated, error) {
		return client.Generate(ctx, &chat.Generate{Model: model, MaxTokens: n}, nil, nil, nil, nil, nil, nil, nil, each, nil)
	}

	for _, n := range []int32{1, 17, 5000} {
		var got int32
		g, err := generate(ctx, "count", n, func(c *chat.ToolCall) error {
			got++
			if want := fmt.Sprintf("call-%d", got); c.ID != want || c.Arguments != fmt.Sprintf(`{"n":%d}`, got) {
				return fmt.Errorf("call %d is %q %q", got, c.ID, c.Arguments)
			}
			return nil
		})
		if err != nil || got != n || len(g.ToolCalls) != 0 {
			t.Fatalf("%d calls: got %d, %v", n, got, err)
		}
	}

	// An engine that never ends the stream ends with its caller.
	forever, stop := context.WithCancel(ctx)
	var seen int
	_, err = generate(forever, "forever", 0, func(*chat.ToolCall) error {
		if seen++; seen == 100 {
			stop()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("forever: %v", err)
	}

	// A caller that refuses a record cancels the call with its error.
	refused := errors.New("enough")
	if _, err := generate(ctx, "count", 50, func(c *chat.ToolCall) error {
		if c.ID == "call-2" {
			return refused
		}
		return nil
	}); !errors.Is(err, refused) {
		t.Fatalf("refused: %v", err)
	}

	var ended *enginechannel.Ended
	var before int
	if _, err := generate(ctx, "fail", 0, func(*chat.ToolCall) error { before++; return nil }); !errors.As(err, &ended) || ended.Reason != base.DoneReasonFailed || before != 3 {
		t.Fatalf("fail: %d records, %v", before, err)
	}
	if _, err := generate(ctx, "large", 0, func(*chat.ToolCall) error { return errors.New("a record past one frame arrived") }); !errors.As(err, &ended) || ended.Reason != base.DoneReasonFailed {
		t.Fatalf("large: %v", err)
	}

	var streamed int
	g, err := generate(ctx, "old", 0, func(*chat.ToolCall) error { streamed++; return nil })
	if err != nil || streamed != 0 || len(g.ToolCalls) != 2 {
		t.Fatalf("old: %d streamed, %+v, %v", streamed, g, err)
	}

	// The channel still serves after every ending above.
	if g, err := generate(ctx, "count", 1, nil); err != nil || g == nil {
		t.Fatalf("after: %v", err)
	}
}
