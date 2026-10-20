package enginebuild

import (
	"os"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
)

func TestMain(m *testing.M) {
	done := statetest.ProtectTemp()
	code := m.Run()
	done()
	os.Exit(code)
}
