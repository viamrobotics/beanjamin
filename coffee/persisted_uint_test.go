package coffee

import (
	"os"
	"path/filepath"
	"testing"

	"go.viam.com/rdk/logging"
)

func TestPersistedUintRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VIAM_MODULE_DATA", dir)
	logger := logging.NewTestLogger(t)

	first := newPersistedUint(logger, servingAreaFrameName, servingSlotFile)
	if got := first.get(); got != 0 {
		t.Errorf("get() on an empty store = %d, want 0", got)
	}

	first.set(logger, 7)
	if got := first.get(); got != 7 {
		t.Errorf("get() after set = %d, want 7", got)
	}

	second := newPersistedUint(logger, servingAreaFrameName, servingSlotFile)
	if got := second.get(); got != 7 {
		t.Errorf("get() on a reloaded store = %d, want 7", got)
	}
}

func TestPersistedUintWithoutModuleData(t *testing.T) {
	t.Setenv("VIAM_MODULE_DATA", "")
	logger := logging.NewTestLogger(t)

	st := newPersistedUint(logger, servingAreaFrameName, servingSlotFile)
	st.set(logger, 3)
	if got := st.get(); got != 3 {
		t.Errorf("in-memory get() = %d, want 3", got)
	}
}

func TestPersistedUintCorruptFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VIAM_MODULE_DATA", dir)
	logger := logging.NewTestLogger(t)

	if err := os.WriteFile(filepath.Join(dir, servingSlotFile), []byte("not a number"), 0o644); err != nil {
		t.Fatalf("seeding a corrupt file: %v", err)
	}

	if got := newPersistedUint(logger, servingAreaFrameName, servingSlotFile).get(); got != 0 {
		t.Errorf("get() with a corrupt file = %d, want 0", got)
	}
}
