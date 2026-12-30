package coffee

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"go.viam.com/rdk/logging"
)

// queuePausedFile, under VIAM_MODULE_DATA, exists while the queue is paused or
// an order is on the arm. Only its presence counts, so a power cut can't leave
// it half written; what it holds, the order on the arm, is for the log.
const queuePausedFile = "queue-paused"

// loadPause returns whether the queue starts paused, and the file later pauses
// are kept in (empty when there is nowhere to keep one). A saved pause that
// can't be looked up counts as a pause: the arm must not move on a guess.
func loadPause(logger logging.Logger) (paused bool, path string) {
	dir := os.Getenv("VIAM_MODULE_DATA")
	if dir == "" {
		logger.Errorf("queue pause: VIAM_MODULE_DATA is unset, so there is no telling whether the queue was paused — " +
			"starting paused, and will on every start; send 'proceed' to resume")
		return true, ""
	}
	path = filepath.Join(dir, queuePausedFile)

	entries, err := os.ReadDir(dir)
	if err != nil {
		logger.Errorf("queue pause: %v, so there is no telling whether the queue was paused — "+
			"starting paused; send 'proceed' to resume", err)
		return true, path
	}
	paused = slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == queuePausedFile })
	if !paused {
		return false, path
	}
	interrupted, err := os.ReadFile(path)
	if err != nil {
		logger.Warnf("queue pause: %v, so there is no telling whether an order was interrupted", err)
	}
	if len(interrupted) > 0 {
		logger.Errorf("the service stopped in the middle of order %s — starting paused; %s", interrupted, recoverByHand)
	} else {
		logger.Warnf("the queue was paused before this start and stays paused (%s) — send 'proceed' to resume", path)
	}
	return true, path
}

func writePause(path string, paused bool, runningOrder string) error {
	if paused {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return fmt.Errorf("a restart now would start the queue unpaused: %w", err)
		}
		_, writeErr := f.WriteString(runningOrder)
		if err := errors.Join(writeErr, f.Sync(), f.Close(), syncDir(filepath.Dir(path))); err != nil {
			return fmt.Errorf("a power cut now could start the queue unpaused: %w", err)
		}
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the queue is running, but a restart would bring its last pause back: %w", err)
	}
	if err := syncDir(filepath.Dir(path)); err != nil {
		return fmt.Errorf("the queue is running, but a power cut could bring its last pause back: %w", err)
	}
	return nil
}

// syncDir flushes a directory, without which a file just created in it or
// removed from it can revert on power loss.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
