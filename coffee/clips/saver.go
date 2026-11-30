// Package clips saves each order's camera clip through the video-store
// multiplexer and keeps an on-disk pending-clip record per order so a scheduled
// sweep can recover the clip for any order interrupted before its save ran.
package clips

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"beanjamin/coffee/order"

	"go.viam.com/rdk/logging"
)

const (
	clipLead        = 15 * time.Second
	clipTrail       = 15 * time.Second
	maxBrewDuration = 10 * time.Minute

	// The video-store writes video in fixed-length segments and a synchronous
	// ("async":false) save can only slice segments that have already rolled over and
	// closed on disk — so the clip's `to` must sit at least one segment + a flush margin
	// in the past before we issue the save, or the trailing footage won't be there yet.
	//
	// segmentDuration mirrors the module's hardcoded `segmentSeconds` (30s). It is NOT
	// operator-configurable; if the module changes it, update this. Defined at:
	// https://github.com/viam-modules/video-store/blob/main/videostore/videostore.go#L33
	segmentDuration = 30 * time.Second
	clipFlushMargin = 5 * time.Second

	clipSaveTimeout = 60 * time.Second
)

// DoCommander is the one method Saver needs from the video-store multiplexer.
// Keeping it this small lets tests pass in a fake.
type DoCommander interface {
	DoCommand(ctx context.Context, cmd map[string]any) (map[string]any, error)
}

// Saver requests order clips from the video-store multiplexer and manages the
// pending-clip records that make interrupted saves recoverable. Configured,
// WritePendingSave, and SaveOrderVideoAsync treat a nil *Saver as one with no
// multiplexer and no records directory; CleanupPendingClips needs a real one.
type Saver struct {
	mux        DoCommander
	recordsDir string
	logger     logging.Logger
}

// NewSaver builds a Saver over mux (nil when cam_storage_mux_name is unset),
// writing pending-clip records to recordsDir ("" disables them). logger is the
// service logger the cleanup sweep logs through.
func NewSaver(mux DoCommander, recordsDir string, logger logging.Logger) *Saver {
	return &Saver{mux: mux, recordsDir: recordsDir, logger: logger}
}

// Configured reports whether a video-store multiplexer is wired in, i.e.
// whether order clips are requested at all.
func (s *Saver) Configured() bool {
	return s != nil && s.mux != nil
}

func (s *Saver) dir() string {
	if s == nil {
		return ""
	}
	return s.recordsDir
}

func formatClipTimestampUTC(t time.Time) string {
	return t.UTC().Format("2006-01-02_15-04-05") + "Z"
}

type pendingSave struct {
	Order     pendingClipOrder `json:"order"`
	VideoFrom time.Time        `json:"video_from"`
}

type pendingClipOrder struct {
	ID    string `json:"id"`
	Drink string `json:"drink"`
}

func (p pendingClipOrder) order() order.Order {
	return order.Order{ID: p.ID, Drink: p.Drink}
}

// WritePendingSave records that order's clip window opens at videoFrom, so
// CleanupPendingClips can recover the clip if the order never reaches its save.
// It is a no-op when no records directory is configured.
func (s *Saver) WritePendingSave(order order.Order, videoFrom time.Time, logger logging.Logger) {
	if s.dir() == "" {
		return
	}
	data, err := json.Marshal(pendingSave{
		Order:     pendingClipOrder{ID: order.ID, Drink: order.Drink},
		VideoFrom: videoFrom,
	})
	if err != nil {
		logger.Warnf("cam storage: failed to marshal pending save: %v", err)
		return
	}
	if err := os.WriteFile(filepath.Join(s.recordsDir, order.ID+".json"), data, 0o600); err != nil {
		logger.Warnf("cam storage: failed to write pending save: %v", err)
	}
}

func (s *Saver) clearPendingSave(orderID string, logger logging.Logger) {
	if s.dir() == "" {
		return
	}
	path := filepath.Join(s.recordsDir, orderID+".json")
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		logger.Warnf("cam storage: failed to clear pending save: %v", err)
	}
}

// CleanupPendingClips attempts a video save for every remaining pending-clip record,
// removing each record only once its save succeeds. Intended to be called via a Viam
// scheduled job to catch any orders interrupted before they could save (e.g. machine
// restart mid-brew).
func (s *Saver) CleanupPendingClips() (map[string]any, error) {
	s.logger.Infof("cam storage: cleanup job starting")
	if s.recordsDir == "" {
		s.logger.Infof("cam storage: cleanup job nothing to do — no data_dir configured")
		return map[string]any{"saved": 0, "failed": 0, "skipped": 0}, nil
	}
	entries, err := os.ReadDir(s.recordsDir)
	if err != nil {
		return nil, fmt.Errorf("read pending clips dir: %w", err)
	}
	var records []os.DirEntry
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			records = append(records, entry)
		}
	}
	if s.mux == nil {
		if len(records) == 0 {
			return map[string]any{"saved": 0, "failed": 0, "skipped": 0}, nil
		}
		return nil, fmt.Errorf("cam storage: %d pending clip record(s) in %s left in place: no cam_storage_mux_name configured",
			len(records), s.recordsDir)
	}
	var saved, failed, skipped int
	for _, entry := range records {
		path := filepath.Join(s.recordsDir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			s.logger.Warnf("cam storage: cleanup: failed to read %s: %v", entry.Name(), err)
			skipped++
			continue
		}
		var ps pendingSave
		if err := json.Unmarshal(data, &ps); err != nil {
			s.logger.Warnf("cam storage: cleanup: corrupt pending clip %s removed without save: %v", entry.Name(), err)
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				s.logger.Warnf("cam storage: cleanup: failed to remove corrupt file %s: %v", entry.Name(), err)
			}
			skipped++
			continue
		}
		if clipMayStillBeOpen(ps, time.Now().UTC()) {
			skipped++
			continue
		}
		orderLogger := s.logger.WithFields("order_id", ps.Order.ID)
		orderLogger.Infof("cam storage: cleanup: attempting save for interrupted %s order", ps.Order.Drink)
		clipFrom := ps.VideoFrom.Add(-clipLead)
		clipTo := ps.VideoFrom.Add(maxBrewDuration + clipLead)
		if !s.issueVideoSave(ps.Order.order(), clipFrom, clipTo, fmt.Errorf("interrupted: recovered by scheduled cleanup"), orderLogger) {
			failed++
			continue
		}
		saved++
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			orderLogger.Warnf("cam storage: cleanup: clip saved but failed to remove %s: %v", entry.Name(), err)
		}
	}
	return map[string]any{"saved": saved, "failed": failed, "skipped": skipped}, nil
}

func clipMayStillBeOpen(ps pendingSave, now time.Time) bool {
	orderMayStillRun := ps.VideoFrom.Add(maxBrewDuration)
	lastSegmentClosed := orderMayStillRun.Add(clipLead + segmentDuration + clipFlushMargin)
	return now.Before(lastSegmentClosed)
}

// SaveOrderVideoAsync launches a background goroutine that waits for the trailing segment
// to close, then asks the cam storage multiplexer to slice the order's [from, to] window.
// execErr is nil when the order finished the brew sequence; non-nil records failure (including panic) in metadata.
// logger is the order-scoped logger, captured by the detached goroutine because
// the save outlives the order.
func (s *Saver) SaveOrderVideoAsync(order order.Order, from time.Time, execErr error, logger logging.Logger) {
	if !s.Configured() {
		logger.Infof("cam storage: skip save — no cam_storage_mux_name configured")
		s.clearPendingSave(order.ID, logger)
		return
	}
	clipFrom := from.Add(-clipLead)
	clipTo := time.Now().UTC().Add(clipTrail)
	logger.Infof("cam storage: scheduling save — [%s, %s], waiting for trailing segment to close",
		formatClipTimestampUTC(clipFrom), formatClipTimestampUTC(clipTo))
	go func() {
		if wait := time.Until(clipTo.Add(segmentDuration + clipFlushMargin)); wait > 0 {
			time.Sleep(wait)
		}
		s.saveOrderVideoAndClear(order, clipFrom, clipTo, execErr, logger)
	}()
}

func (s *Saver) saveOrderVideoAndClear(order order.Order, clipFrom, clipTo time.Time, execErr error, logger logging.Logger) {
	if s.issueVideoSave(order, clipFrom, clipTo, execErr, logger) {
		s.clearPendingSave(order.ID, logger)
	}
}

func (s *Saver) issueVideoSave(order order.Order, clipFrom, clipTo time.Time, execErr error, logger logging.Logger) bool {
	status := "ok"
	if execErr != nil {
		status = "failed"
	}
	meta, err := json.Marshal(map[string]string{
		"order_id":     order.ID,
		"order_status": status,
	})
	if err != nil {
		logger.Warnf("cam storage: skip save: metadata: %v", err)
		return false
	}
	cmd := map[string]any{
		"command":  "save",
		"from":     formatClipTimestampUTC(clipFrom),
		"to":       formatClipTimestampUTC(clipTo),
		"metadata": string(meta),
		"tags":     []string{order.ID},
		"async":    false,
	}
	logger.Infof("cam storage: issuing save — from=%s to=%s",
		formatClipTimestampUTC(clipFrom), formatClipTimestampUTC(clipTo))
	ctx, cancel := context.WithTimeout(context.Background(), clipSaveTimeout)
	defer cancel()
	resp, err := s.mux.DoCommand(ctx, cmd)
	if err != nil {
		logger.Errorf("cam storage: save failed: %v", err)
		return false
	}
	if errs, ok := resp["errors"].(map[string]any); ok && len(errs) > 0 {
		for store, msg := range errs {
			logger.Errorf("cam storage: save failed on %q: %v", store, msg)
		}
		return false
	}
	logger.Infof("cam storage: saved clip (response: %+v)", resp)
	return true
}
