package diagnosticssensor

import (
	"context"
	"errors"
	"testing"

	"go.viam.com/rdk/data"
	"go.viam.com/rdk/logging"
)

func TestReadingsReturnsEachScanOnce(t *testing.T) {
	ctx := context.Background()
	s := &diagnosticsSensor{logger: logging.NewTestLogger(t)}

	if _, err := s.Readings(ctx, nil); !errors.Is(err, data.ErrNoCaptureToStore) {
		t.Fatalf("Readings before any scan: err = %v, want ErrNoCaptureToStore", err)
	}

	s.PushDiagnosticReading(map[string]any{"scan_id": "a"})
	s.PushDiagnosticReading(map[string]any{"scan_id": "b"})
	for _, want := range []string{"a", "b"} {
		r, err := s.Readings(ctx, nil)
		if err != nil {
			t.Fatalf("Readings: %v", err)
		}
		if r["scan_id"] != want {
			t.Errorf("scan_id = %v, want %v", r["scan_id"], want)
		}
	}
	if _, err := s.Readings(ctx, nil); !errors.Is(err, data.ErrNoCaptureToStore) {
		t.Fatalf("Readings after draining: err = %v, want ErrNoCaptureToStore", err)
	}
}

func TestGetLatestSurvivesCapture(t *testing.T) {
	ctx := context.Background()
	s := &diagnosticsSensor{logger: logging.NewTestLogger(t)}

	resp, err := s.DoCommand(ctx, map[string]any{"get_latest": true})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp["reading"]; ok {
		t.Fatalf("get_latest before any scan = %v, want no reading", resp)
	}

	s.PushDiagnosticReading(map[string]any{"scan_id": "a", "cups_available": 3.0})
	if _, err := s.Readings(ctx, nil); err != nil {
		t.Fatal(err)
	}
	resp, err = s.DoCommand(ctx, map[string]any{"get_latest": true})
	if err != nil {
		t.Fatal(err)
	}
	reading, _ := resp["reading"].(map[string]any)
	if reading["cups_available"] != 3.0 {
		t.Fatalf("get_latest reading = %v, want the last scan's", resp)
	}
}

func TestPendingIsBounded(t *testing.T) {
	s := &diagnosticsSensor{logger: logging.NewTestLogger(t)}
	for i := 0; i < maxPending+5; i++ {
		s.PushDiagnosticReading(map[string]any{"i": i})
	}
	if len(s.pending) != maxPending {
		t.Fatalf("pending = %d, want %d", len(s.pending), maxPending)
	}
	if s.pending[0]["i"] != 5 {
		t.Fatalf("oldest kept = %v, want 5 (the oldest five dropped)", s.pending[0]["i"])
	}
}
