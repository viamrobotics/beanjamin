package customerdetector

import (
	"encoding/json"
	"image"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func testFrame() image.Image { return image.NewRGBA(image.Rect(0, 0, 8, 8)) }

func readMisidentification(t *testing.T, cd *customerDetector, id string) misidentification {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(cd.dataDir, misidentifiedDir, id+".json"))
	if err != nil {
		t.Fatalf("read record: %v", err)
	}
	var rec misidentification
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatalf("decode record: %v", err)
	}
	return rec
}

func TestSaveMisidentificationWritesFrameAndRecordOutsideKnownFaces(t *testing.T) {
	cd := newTestDetector(t)
	cd.customers["jack@example.com"] = &customerRecord{Name: "Jack", Email: "jack@example.com"}
	at := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	id, err := cd.saveMisidentification(testFrame(), "jack@example.com", 0.62, at)
	if err != nil {
		t.Fatalf("saveMisidentification: %v", err)
	}
	if want := strconv.FormatInt(at.UnixNano(), 10); id != want {
		t.Fatalf("id = %q, want %q", id, want)
	}
	if _, err := os.Stat(filepath.Join(cd.dataDir, misidentifiedDir, id+".jpeg")); err != nil {
		t.Fatalf("frame not written: %v", err)
	}
	if n := countFiles(t, filepath.Join(cd.dataDir, knownFacesDir)); n != 0 {
		t.Fatalf("known_faces holds %d files, want 0", n)
	}
	got := readMisidentification(t, cd, id)
	want := misidentification{MatchedEmail: "jack@example.com", MatchedName: "Jack", Confidence: 0.62, At: at}
	if !got.At.Equal(want.At) {
		t.Fatalf("at = %v, want %v", got.At, want.At)
	}
	got.At = want.At
	if got != want {
		t.Fatalf("record = %+v, want %+v", got, want)
	}
}

func TestSaveMisidentificationForUnknownCustomerLeavesNameEmpty(t *testing.T) {
	cd := newTestDetector(t)
	id, err := cd.saveMisidentification(testFrame(), "gone@example.com", 0.7, time.Now())
	if err != nil {
		t.Fatalf("saveMisidentification: %v", err)
	}
	if got := readMisidentification(t, cd, id); got.MatchedName != "" || got.MatchedEmail != "gone@example.com" {
		t.Fatalf("record = %+v, want empty name for gone@example.com", got)
	}
}

func TestSaveMisidentificationRejectsBadEmail(t *testing.T) {
	cd := newTestDetector(t)
	for _, email := range []string{"", "../x"} {
		if _, err := cd.saveMisidentification(testFrame(), email, 0.5, time.Now()); err == nil {
			t.Fatalf("saveMisidentification(%q) succeeded, want error", email)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(cd.dataDir, misidentifiedDir))
	if len(entries) != 0 {
		t.Fatalf("misidentified holds %d files, want 0", len(entries))
	}
}

func TestResolveMisidentificationFillsActualEmail(t *testing.T) {
	cd := newTestDetector(t)
	at := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	id, err := cd.saveMisidentification(testFrame(), "jack@example.com", 0.62, at)
	if err != nil {
		t.Fatalf("saveMisidentification: %v", err)
	}
	if _, err := cd.resolveMisidentification(id, "joe@example.com"); err != nil {
		t.Fatalf("resolveMisidentification: %v", err)
	}
	got := readMisidentification(t, cd, id)
	if got.ActualEmail != "joe@example.com" || got.MatchedEmail != "jack@example.com" || got.Confidence != 0.62 || !got.At.Equal(at) {
		t.Fatalf("record = %+v", got)
	}
}

func TestResolveMisidentificationRejectsBadInput(t *testing.T) {
	cd := newTestDetector(t)
	id, err := cd.saveMisidentification(testFrame(), "jack@example.com", 0.62, time.Now())
	if err != nil {
		t.Fatalf("saveMisidentification: %v", err)
	}
	cases := []struct{ id, email string }{
		{"../1", "joe@example.com"},
		{"12a", "joe@example.com"},
		{"", "joe@example.com"},
		{id, "nope"},
		{"999", "joe@example.com"},
	}
	for _, c := range cases {
		if _, err := cd.resolveMisidentification(c.id, c.email); err == nil {
			t.Errorf("resolveMisidentification(%q, %q) succeeded, want error", c.id, c.email)
		}
	}
	if _, err := os.Stat(filepath.Join(cd.dataDir, misidentifiedDir, "999.json")); !os.IsNotExist(err) {
		t.Fatalf("999.json exists or stat failed: %v", err)
	}
}
