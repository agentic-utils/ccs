package state

import (
	"os"
	"testing"

	"github.com/agentic-utils/ccs/internal/testenv"
)

func TestMain(m *testing.M) {
	cleanHome := testenv.Start()
	code := m.Run()
	cleanHome()
	os.Exit(code)
}
