package coffee

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"go.viam.com/rdk/logging"
)

// persistedUint is a number kept in a file under VIAM_MODULE_DATA so it
// survives reconfigures and restarts: the next serving slot, or the side the
// chocolate dispenser's lever stands on. Without VIAM_MODULE_DATA it lives in
// memory only.
type persistedUint struct {
	mu    sync.Mutex
	value uint64
	label string
	path  string
}

func newPersistedUint(logger logging.Logger, label, file string) *persistedUint {
	st := &persistedUint{label: label}

	dir := os.Getenv("VIAM_MODULE_DATA")
	if dir == "" {
		logger.Warnf("%s: VIAM_MODULE_DATA is unset — its value will be kept in "+
			"memory only and restart at 0 after a reconfigure", label)
		return st
	}
	st.path = filepath.Join(dir, file)

	raw, err := os.ReadFile(st.path)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warnf("%s: reading %s: %v — starting at 0", label, st.path, err)
		}
		return st
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		logger.Warnf("%s: %s holds %q, which is not a number: %v — starting at 0",
			label, st.path, string(raw), err)
		return st
	}

	st.value = n
	logger.Infof("%s: resuming at %d (loaded from %s)", label, n, st.path)
	return st
}

func (st *persistedUint) get() uint64 {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.value
}

func (st *persistedUint) set(logger logging.Logger, value uint64) {
	st.mu.Lock()
	st.value = value
	path := st.path
	st.mu.Unlock()

	if path == "" {
		return
	}
	if err := os.WriteFile(path, []byte(strconv.FormatUint(value, 10)), 0o644); err != nil {
		logger.Warnf("%s: persisting %d to %s: %v", st.label, value, path, err)
	}
}
