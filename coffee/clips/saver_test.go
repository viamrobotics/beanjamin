package clips

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"beanjamin/coffee/order"

	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/testutils/inject"
)

func newTestSaver(t *testing.T) (*Saver, *inject.GenericService, string) {
	t.Helper()
	dir := t.TempDir()
	cam := inject.NewGenericService("cam-mux")
	c := NewSaver(cam, dir, logging.NewTestLogger(t))
	return c, cam, dir
}

func TestCleanupSkipGate_GuaranteesClosedSegmentWindow(t *testing.T) {
	videoFrom := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)

	gate := videoFrom.Add(maxBrewDuration + clipLead + segmentDuration + clipFlushMargin)
	clipTo := videoFrom.Add(maxBrewDuration + clipLead)

	lag := gate.Sub(clipTo)
	if lag < segmentDuration {
		t.Fatalf("skip gate lets clipTo sit only %s before the earliest allowed now; "+
			"need ≥ segmentDuration (%s) so the trailing segment is closed", lag, segmentDuration)
	}
	if want := segmentDuration + clipFlushMargin; lag != want {
		t.Errorf("gate-to-clipTo lag = %s, want %s", lag, want)
	}
	if !clipTo.Before(gate) {
		t.Errorf("clipTo %s is not before the earliest allowed now %s — clamp removal is unsafe", clipTo, gate)
	}
}

func TestSaveOrderVideoAndClear_ClearsOnlyOnSuccess(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name      string
		doFunc    func(ctx context.Context, cmd map[string]any) (map[string]any, error)
		wantClear bool
	}{
		{
			name: "success clears record",
			doFunc: func(_ context.Context, _ map[string]any) (map[string]any, error) {
				return map[string]any{"filename": "clip.mp4"}, nil
			},
			wantClear: true,
		},
		{
			name: "transport error keeps record",
			doFunc: func(_ context.Context, _ map[string]any) (map[string]any, error) {
				return nil, context.DeadlineExceeded
			},
			wantClear: false,
		},
		{
			name: "per-store errors keep record",
			doFunc: func(_ context.Context, _ map[string]any) (map[string]any, error) {
				return map[string]any{"errors": map[string]any{"store0": "filename too long"}}, nil
			},
			wantClear: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, cam, dir := newTestSaver(t)
			cam.DoFunc = tc.doFunc

			order := order.NewOrder("espresso", "Ada", "hi", "bye")
			c.WritePendingSave(order, now, c.logger)
			path := filepath.Join(dir, order.ID+".json")
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("pending record was not written: %v", err)
			}

			c.saveOrderVideoAndClear(order, now.Add(-clipLead), now.Add(clipTrail), nil, c.logger)

			_, err := os.Stat(path)
			cleared := os.IsNotExist(err)
			if cleared != tc.wantClear {
				t.Fatalf("pending record cleared = %v, want %v (stat err: %v)", cleared, tc.wantClear, err)
			}
		})
	}
}

func TestSaveOrderVideoAndClear_NoStorageDropsRecord(t *testing.T) {
	dir := t.TempDir()
	c := NewSaver(nil, dir, logging.NewTestLogger(t))
	o := order.NewOrder("espresso", "Ada", "hi", "bye")
	c.WritePendingSave(o, time.Now().UTC(), c.logger)
	path := filepath.Join(dir, o.ID+".json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("pending record was not written: %v", err)
	}

	c.SaveOrderVideoAsync(o, time.Now().UTC(), nil, c.logger)

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected pending record dropped when no cam storage, stat err: %v", err)
	}
}

func TestIssueVideoSave_RequestShape(t *testing.T) {
	c, cam, _ := newTestSaver(t)
	var got map[string]any
	cam.DoFunc = func(_ context.Context, cmd map[string]any) (map[string]any, error) {
		got = cmd
		return map[string]any{}, nil
	}

	o := order.NewOrder("espresso", "Ada", "hi", "bye")
	from := time.Now().UTC().Add(-clipLead)
	to := time.Now().UTC().Add(clipTrail)

	if ok := c.issueVideoSave(o, from, to, context.DeadlineExceeded, c.logger); !ok {
		t.Fatalf("issueVideoSave returned false on a clean response")
	}

	if got["command"] != "save" {
		t.Errorf("command = %v, want save", got["command"])
	}
	if got["async"] != false {
		t.Errorf("async = %v, want false (sync save so failures surface)", got["async"])
	}
	tags, _ := got["tags"].([]string)
	if len(tags) != 1 || tags[0] != o.ID {
		t.Errorf("tags = %v, want [%s]", got["tags"], o.ID)
	}

	var meta map[string]string
	if err := json.Unmarshal([]byte(got["metadata"].(string)), &meta); err != nil {
		t.Fatalf("metadata not valid JSON: %v", err)
	}
	if len(meta) != 2 {
		t.Errorf("metadata has %d keys (%v), want exactly order_id+order_status", len(meta), meta)
	}
	if meta["order_id"] != o.ID {
		t.Errorf("metadata order_id = %q, want %q", meta["order_id"], o.ID)
	}
	if meta["order_status"] != "failed" {
		t.Errorf("metadata order_status = %q, want failed (execErr was set)", meta["order_status"])
	}
}

func writeStalePendingSave(t *testing.T, c *Saver, dir string) string {
	t.Helper()
	o := order.NewOrder("espresso", "Ada", "hi", "bye")
	c.WritePendingSave(o, time.Now().UTC().Add(-time.Hour), c.logger)
	path := filepath.Join(dir, o.ID+".json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("pending record was not written: %v", err)
	}
	return path
}

func TestCleanupPendingClips_NoStorageKeepsRecords(t *testing.T) {
	c, _, dir := newTestSaver(t)
	path := writeStalePendingSave(t, c, dir)
	c.mux = nil

	resp, err := c.CleanupPendingClips()
	if err == nil {
		t.Fatalf("expected error for pending records with no cam storage, got resp %v", resp)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("pending record should be kept when no cam storage, stat err: %v", err)
	}
}

func TestCleanupPendingClips_NoStorageNoRecords(t *testing.T) {
	c := NewSaver(nil, t.TempDir(), logging.NewTestLogger(t))
	resp, err := c.CleanupPendingClips()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp["saved"] != 0 || resp["failed"] != 0 || resp["skipped"] != 0 {
		t.Errorf("resp = %v, want all zero counts", resp)
	}
}

func TestCleanupPendingClips_RemovesOnlyOnSuccess(t *testing.T) {
	cases := []struct {
		name        string
		doFunc      func(ctx context.Context, cmd map[string]any) (map[string]any, error)
		wantSaved   int
		wantFailed  int
		wantRemoved bool
	}{
		{
			name: "success removes record",
			doFunc: func(_ context.Context, _ map[string]any) (map[string]any, error) {
				return map[string]any{"filename": "clip.mp4"}, nil
			},
			wantSaved:   1,
			wantRemoved: true,
		},
		{
			name: "transport error keeps record",
			doFunc: func(_ context.Context, _ map[string]any) (map[string]any, error) {
				return nil, context.DeadlineExceeded
			},
			wantFailed: 1,
		},
		{
			name: "per-store errors keep record",
			doFunc: func(_ context.Context, _ map[string]any) (map[string]any, error) {
				return map[string]any{"errors": map[string]any{"store0": "filename too long"}}, nil
			},
			wantFailed: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, cam, dir := newTestSaver(t)
			cam.DoFunc = tc.doFunc
			path := writeStalePendingSave(t, c, dir)

			resp, err := c.CleanupPendingClips()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if resp["saved"] != tc.wantSaved || resp["failed"] != tc.wantFailed || resp["skipped"] != 0 {
				t.Errorf("resp = %v, want saved=%d failed=%d skipped=0", resp, tc.wantSaved, tc.wantFailed)
			}
			_, statErr := os.Stat(path)
			if removed := os.IsNotExist(statErr); removed != tc.wantRemoved {
				t.Fatalf("record removed = %v, want %v (stat err: %v)", removed, tc.wantRemoved, statErr)
			}
		})
	}
}

func TestIssueVideoSave_BoundedByTimeout(t *testing.T) {
	c, cam, _ := newTestSaver(t)
	var deadline time.Time
	var hasDeadline bool
	cam.DoFunc = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		deadline, hasDeadline = ctx.Deadline()
		return map[string]any{}, nil
	}

	start := time.Now()
	o := order.NewOrder("espresso", "Ada", "hi", "bye")
	c.issueVideoSave(o, start.Add(-clipLead), start.Add(clipTrail), nil, c.logger)

	if !hasDeadline {
		t.Fatal("save DoCommand context has no deadline")
	}
	if deadline.After(start.Add(clipSaveTimeout + time.Second)) {
		t.Errorf("deadline %s exceeds clipSaveTimeout (%s) from start", deadline.Sub(start), clipSaveTimeout)
	}
}

func TestWritePendingSave_StoresNoCustomerDataAndIsPrivate(t *testing.T) {
	c, _, dir := newTestSaver(t)
	o := order.NewOrder("espresso", "Placeholder Name", "hello Placeholder Name", "bye")
	o.ModifiedCustomerName = "Placeholdr Name"
	o.CustomerEmail = "customer@example.com"
	videoFrom := time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC)

	c.WritePendingSave(o, videoFrom, c.logger)

	path := filepath.Join(dir, o.ID+".json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("pending record was not written: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("record mode = %o, want 600", perm)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	for _, leaked := range []string{"Placeholder", "Placeholdr", "customer@example.com", "hello"} {
		if strings.Contains(string(data), leaked) {
			t.Errorf("record contains %q: %s", leaked, data)
		}
	}
	var ps pendingSave
	if err := json.Unmarshal(data, &ps); err != nil {
		t.Fatalf("decode record: %v", err)
	}
	if ps.Order.ID != o.ID || ps.Order.Drink != "espresso" || !ps.VideoFrom.Equal(videoFrom) {
		t.Errorf("record = %+v, want order %s / espresso / %s", ps, o.ID, videoFrom)
	}
}

func TestCleanupPendingClips_RecoversFullOrderRecord(t *testing.T) {
	c, cam, dir := newTestSaver(t)
	var tags []string
	cam.DoFunc = func(_ context.Context, cmd map[string]any) (map[string]any, error) {
		tags, _ = cmd["tags"].([]string)
		return map[string]any{}, nil
	}

	o := order.NewOrder("lungo", "Placeholder Name", "hi", "bye")
	o.CustomerEmail = "customer@example.com"
	fullRecord, err := json.Marshal(struct {
		Order     order.Order `json:"order"`
		VideoFrom time.Time   `json:"video_from"`
	}{o, time.Now().UTC().Add(-time.Hour)})
	if err != nil {
		t.Fatalf("marshal full-order record: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, o.ID+".json"), fullRecord, 0o600); err != nil {
		t.Fatalf("write full-order record: %v", err)
	}

	resp, err := c.CleanupPendingClips()
	if err != nil {
		t.Fatalf("CleanupPendingClips error: %v", err)
	}
	if resp["saved"] != 1 {
		t.Errorf("saved = %v, want 1 (resp %v)", resp["saved"], resp)
	}
	if len(tags) != 1 || tags[0] != o.ID {
		t.Errorf("save tags = %v, want [%s]", tags, o.ID)
	}
}
