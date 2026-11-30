package icevision

import (
	"bytes"
	"context"
	"fmt"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.viam.com/rdk/logging"
)

type annotateFramesKey struct{}

// WithFrameSaving marks ctx as a hand-run action that should leave annotated
// frames behind.
func WithFrameSaving(ctx context.Context) context.Context {
	return context.WithValue(ctx, annotateFramesKey{}, true)
}

func frameSavingOn(ctx context.Context) bool {
	on, _ := ctx.Value(annotateFramesKey{}).(bool)
	return on
}

// FramesWanted reports whether this measurement should leave a frame: every
// one an order takes, and a hand-run action's only when it asked. orderID is
// the order in progress, "" outside one.
func FramesWanted(ctx context.Context, orderID string) bool {
	return frameSavingOn(ctx) || orderID != ""
}

const frameJPEGQuality = 85

// SaveFrame annotates and writes one frame. outcome names how the run ended and
// becomes a path segment, so it is a slug and not prose; note says anything the
// picture cannot be trusted on by itself, such as a frame that predates the
// failure it documents. orderID is the order in progress, "" outside one.
//
// A no-op unless save_motion_requests_dir is set and this measurement wants a
// frame, and when there is no frame at all — the loop may never have got one, and
// the loop's own tests inject readings without one. Failures are logged, never
// returned: this is debugging output and must not cost a drink that is already
// poured.
func (d *Detector) SaveFrame(
	ctx context.Context, logger logging.Logger, orderID string, m Measurement, outcome, note string, elapsed time.Duration,
) {
	dir := d.p.SaveDir
	if dir == "" || m.Frame == nil || !FramesWanted(ctx, orderID) {
		return
	}
	caption := fmt.Sprintf("%s after %s — contrast %s, shadow %s",
		strings.ReplaceAll(outcome, "_", " "), elapsed.Round(time.Millisecond),
		describeReading(m.Contrast), describeShadow(m))
	if note != "" {
		caption += " — " + note
	}
	annotated, err := annotateFrame(d.p.Band(), m, caption)
	if err != nil {
		logger.Warnf("dispensing ice: annotating the final frame: %v", err)
		return
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, annotated, &jpeg.Options{Quality: frameJPEGQuality}); err != nil {
		logger.Warnf("dispensing ice: encoding the final frame: %v", err)
		return
	}

	tagDir := frameTagDir(dir, orderID, outcome)
	if err := os.MkdirAll(tagDir, 0o755); err != nil {
		logger.Warnf("dispensing ice: saving the final frame: create dir: %v", err)
		return
	}
	name := filepath.Join(tagDir, fmt.Sprintf("%s_ice_dispense.jpg", time.Now().Format("20060102_150405.000")))
	if err := os.WriteFile(name, buf.Bytes(), 0o600); err != nil {
		logger.Warnf("dispensing ice: saving the final frame: %v", err)
		return
	}
	logger.Infof("dispensing ice: saved the annotated final frame (%d bytes) to %s", buf.Len(), name)
}

// frameTagDir nests the frame under the same tag= segments the plan requests
// use, so the data manager tags it on sync and the data page can filter ice
// frames by order and by outcome. An order ID is absent for a hand-run action,
// and is then simply skipped.
func frameTagDir(baseDir, orderID, outcome string) string {
	parts := []string{baseDir}
	for _, tag := range []string{orderID, "ice_dispense", "ice_" + outcome} {
		if tag == "" {
			continue
		}
		parts = append(parts, "tag="+tag)
	}
	return filepath.Join(parts...)
}

func describeReading(r Reading) string {
	if !r.Found {
		return "no surface"
	}
	return fmt.Sprintf("row %d", r.Row)
}

func describeShadow(m Measurement) string {
	if !m.Shadow {
		return "off"
	}
	return describeReading(m.Brightness)
}
