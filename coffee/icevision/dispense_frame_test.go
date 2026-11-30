package icevision

import (
	"context"
	"path/filepath"
	"testing"

	"go.viam.com/rdk/logging"
)

func TestFrameTagDir(t *testing.T) {
	for _, tc := range []struct {
		orderID, outcome string
		want             string
	}{
		{"oid", "stopped", filepath.Join("/base", "tag=oid", "tag=ice_dispense", "tag=ice_stopped")},
		{"", "timeout", filepath.Join("/base", "tag=ice_dispense", "tag=ice_timeout")},
	} {
		if got := frameTagDir("/base", tc.orderID, tc.outcome); got != tc.want {
			t.Errorf("frameTagDir(%q, %q) = %q, want %q", tc.orderID, tc.outcome, got, tc.want)
		}
	}
}

func TestSaveFrameIsOptInOffAnOrder(t *testing.T) {
	dir := t.TempDir()
	d := NewDetector(nil, Params{SaveDir: dir})
	logger := logging.NewTestLogger(t)
	m := Measurement{Frame: loadFixture(t, "fill_40.jpg")}

	d.SaveFrame(context.Background(), logger, "", m, "stopped", "", 0)
	if wrote := savedFrames(t, dir); len(wrote) != 0 {
		t.Errorf("wrote %v without the annotate flag", wrote)
	}

	d.SaveFrame(WithFrameSaving(context.Background()), logger, "", m, "stopped", "", 0)
	wrote, err := filepath.Glob(filepath.Join(dir, "tag=ice_dispense", "tag=ice_stopped", "*_ice_dispense.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if len(wrote) != 1 {
		t.Errorf("wrote %d frames under the tag dirs with the annotate flag, want 1", len(wrote))
	}
}

func TestSaveFrameDuringAnOrder(t *testing.T) {
	dir := t.TempDir()
	d := NewDetector(nil, Params{SaveDir: dir})

	d.SaveFrame(context.Background(), logging.NewTestLogger(t), "oid", Measurement{Frame: loadFixture(t, "fill_40.jpg")}, "stopped", "", 0)
	wrote, err := filepath.Glob(filepath.Join(dir, "tag=oid", "tag=ice_dispense", "tag=ice_stopped", "*_ice_dispense.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if len(wrote) != 1 {
		t.Errorf("an order's dispense wrote %d frames, want 1", len(wrote))
	}
}

func TestSaveFrameNeedsADirAndAFrame(t *testing.T) {
	ctx := WithFrameSaving(context.Background())
	logger := logging.NewTestLogger(t)
	NewDetector(nil, Params{}).SaveFrame(ctx, logger, "", Measurement{Frame: loadFixture(t, "fill_40.jpg")}, "stopped", "", 0)

	dir := t.TempDir()
	NewDetector(nil, Params{SaveDir: dir}).SaveFrame(ctx, logger, "", Measurement{}, "stopped", "", 0)
	if wrote := savedFrames(t, dir); len(wrote) != 0 {
		t.Errorf("a measurement with no frame wrote %v", wrote)
	}
}

func savedFrames(t *testing.T, dir string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "tag=*", "tag=*", "*.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}
