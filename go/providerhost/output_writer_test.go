package providerhost

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	contentdigest "github.com/openabstractions/abstraction-storage/go/digest"
)

// A provider that serves the runtime only on its leaf, as pytorchd does,
// still stores the pictures it makes: its output writer uploads to the
// provider's own endpoint, which serves its content to this process.
func TestLeafOnlyProviderStoresItsPicture(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		t.Skip("native OutputWriter process proof runs on Windows and Linux")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	content, err := NewDesignatedContent("pictures", privatetest.Dir(t), filepath.Join(privatetest.Dir(t), "uploads.json"), []string{exe}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer content.Component.Close()
	if err := content.Component.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	prepare, err := content.OutputWriter(testEndpoint(t, "outputs"), func(profile, media string) (int64, bool) {
		return 1 << 20, profile == "image" && media == "image/*"
	})
	if err != nil {
		t.Fatal(err)
	}
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	commit, outcome := prepare(t.Context(), inference.Subject{Program: exe}, "image", "image/*", 1<<20)
	if outcome != inference.ContentResolved {
		t.Fatal("output writer refused the runtime", outcome)
	}
	sum := sha256.Sum256(picture.Bytes())
	digest := contentdigest.Hex(sum[:])
	if got := commit(t.Context(), digest, picture.Bytes()); got != inference.ContentResolved {
		t.Fatal("the picture was not stored", got)
	}
	if _, ok := content.Store.Find(digest); !ok {
		t.Fatal("the stored picture is not in the provider's store")
	}
}

// failingListener refuses every accept and records its close.
type failingListener struct{ closed chan struct{} }

func (l *failingListener) Accept() (listen.Conn, error) { return nil, errors.New("accept failed") }
func (l *failingListener) Close() error                 { close(l.closed); return nil }

// A provider whose own endpoint stops accepting closes it and reports why:
// its uploads then fail at once.
func TestSelfContentClosesItsEndpointWhenAcceptFails(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	content, err := NewDesignatedContent("pictures", privatetest.Dir(t), filepath.Join(privatetest.Dir(t), "uploads.json"), []string{exe}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer content.Component.Close()
	reported := make(chan error, 1)
	content.Component.OnError = func(err error) { reported <- err }
	l := &failingListener{closed: make(chan struct{})}
	(&selfContent{listener: l, component: content.Component}).serve(t.Context())
	select {
	case <-l.closed:
	default:
		t.Fatal("the endpoint stayed open after its accept failed")
	}
	select {
	case <-reported:
	default:
		t.Fatal("the stopped endpoint was not reported")
	}
}
