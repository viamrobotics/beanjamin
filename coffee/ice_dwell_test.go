package coffee

import (
	"context"
	"errors"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"beanjamin/coffee/icevision"
	"beanjamin/coffee/order"

	"go.viam.com/rdk/components/board"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/testutils/inject"
)

type recordingPin struct {
	*inject.GPIOPin
	mu       sync.Mutex
	sets     []bool
	fail     error
	failHigh error
}

func newRecordingBoard(t *testing.T) (*inject.Board, *recordingPin) {
	t.Helper()
	pin := &recordingPin{GPIOPin: &inject.GPIOPin{}}
	pin.SetFunc = func(_ context.Context, high bool, _ map[string]interface{}) error {
		pin.mu.Lock()
		defer pin.mu.Unlock()
		pin.sets = append(pin.sets, high)
		if high && pin.failHigh != nil {
			return pin.failHigh
		}
		return pin.fail
	}
	brd := inject.NewBoard("ice-board")
	brd.GPIOPinByNameFunc = func(string) (board.GPIOPin, error) { return pin, nil }
	return brd, pin
}

func (p *recordingPin) history() []bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]bool(nil), p.sets...)
}

const (
	testIceCheckIntervalSec = 0.002
	testIceDispenseMinSec   = 0.001
	testIceDispenseMaxSec   = 0.5
	testIceDispenseSec      = 0.05
)

func insteadOfRealTiming(field *float64, testValue float64) {
	if *field == 0 {
		*field = testValue
	}
}

func iceTestService(t *testing.T, cfg *Config) (*beanjaminCoffee, *recordingPin) {
	t.Helper()
	if cfg == nil {
		cfg = &Config{}
	}
	cfg.CanServeIced = true
	cfg.IceDispensePinName = "ice-pin"
	insteadOfRealTiming(&cfg.IceCheckIntervalSec, testIceCheckIntervalSec)
	insteadOfRealTiming(&cfg.IceDispenseMinSec, testIceDispenseMinSec)
	insteadOfRealTiming(&cfg.IceDispenseMaxSec, testIceDispenseMaxSec)
	insteadOfRealTiming(&cfg.IceDispenseSec, testIceDispenseSec)
	brd, pin := newRecordingBoard(t)
	return &beanjaminCoffee{
		logger:    logging.NewTestLogger(t),
		cfg:       cfg,
		queue:     order.NewQueue(),
		iceBoard:  brd,
		iceVision: icevision.NewDetector(nil, iceVisionParams(cfg)),
	}, pin
}

func loadFixture(t *testing.T, name string) image.Image {
	t.Helper()
	f, err := os.Open(filepath.Join("icevision", "testdata", "icelevel", name))
	if err != nil {
		t.Fatalf("opening fixture: %v", err)
	}
	defer f.Close() //nolint:errcheck // read-only
	img, err := jpeg.Decode(f)
	if err != nil {
		t.Fatalf("decoding %s: %v", name, err)
	}
	return img
}

func savedFrames(t *testing.T, dir string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "tag=*", "tag=*", "*.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func readings(found ...bool) func(context.Context) (icevision.Measurement, error) {
	var i int
	var mu sync.Mutex
	return func(context.Context) (icevision.Measurement, error) {
		mu.Lock()
		defer mu.Unlock()
		f := found[len(found)-1]
		if i < len(found) {
			f = found[i]
		}
		i++
		if !f {
			return icevision.Measurement{}, nil
		}
		return icevision.Measurement{Contrast: icevision.Reading{Row: 570, Step: 40, Found: true}}, nil
	}
}

func shadowReadings(contrast, brightness []bool, brightnessRow int) func(context.Context) (icevision.Measurement, error) {
	var i int
	var mu sync.Mutex
	pick := func(seq []bool, n int) bool {
		if n < len(seq) {
			return seq[n]
		}
		return seq[len(seq)-1]
	}
	return func(context.Context) (icevision.Measurement, error) {
		mu.Lock()
		defer mu.Unlock()
		n := i
		i++
		m := icevision.Measurement{Shadow: true}
		if pick(contrast, n) {
			m.Contrast = icevision.Reading{Row: 570, Step: 40, Found: true}
		}
		if pick(brightness, n) {
			m.Brightness = icevision.Reading{Row: brightnessRow, Step: 180, Found: true}
		}
		return m, nil
	}
}

func TestDwellUntilFullStopsOnDisappearanceAfterSighting(t *testing.T) {
	s, _ := iceTestService(t, nil)
	start := time.Now()
	res, err := s.dwellUntilFull(context.Background(), context.Background(),
		readings(false, false, true, true, false, false))
	if err != nil {
		t.Fatalf("dwellUntilFull: %v", err)
	}
	if res.timedOut || !res.sawSurface {
		t.Errorf("timedOut=%v sawSurface=%v, want false true — it stopped on the measurement", res.timedOut, res.sawSurface)
	}
	if elapsed := time.Since(start); elapsed >= secondsToDuration(s.iceDispenseMaxSec()) {
		t.Errorf("took %s, which is the ceiling — it stopped on the deadline, not on the measurement", elapsed)
	}
}

func TestDwellUntilFullNeedsConfirmedDisappearance(t *testing.T) {
	s, _ := iceTestService(t, nil)
	measure, calls := countingReadings(true, true, false, true, true, false, false)
	if _, err := s.dwellUntilFull(context.Background(), context.Background(), measure); err != nil {
		t.Fatalf("dwellUntilFull: %v", err)
	}
	if got := calls(); got < 7 {
		t.Errorf("stopped after %d readings, want at least 7 — a single dropped frame ended the dispense", got)
	}
}

func TestDwellUntilFullIgnoresLoneFalseSighting(t *testing.T) {
	s, _ := iceTestService(t, &Config{IceDispenseMaxSec: 0.2})
	measure, calls := countingReadings(false, true, false, false, false, false, false, false, false, false)
	start := time.Now()
	res, err := s.dwellUntilFull(context.Background(), context.Background(), measure)
	if err != nil {
		t.Fatalf("dwellUntilFull: %v", err)
	}
	if !res.timedOut || res.sawSurface {
		t.Errorf("timedOut=%v sawSurface=%v, want true false — a lone glare frame armed the latch", res.timedOut, res.sawSurface)
	}
	if elapsed := time.Since(start); elapsed < secondsToDuration(0.2) {
		t.Errorf("returned after %s, before the %v ceiling — a lone glare frame armed the stop latch (%d readings)",
			elapsed, secondsToDuration(0.2), calls())
	}
}

func TestDwellUntilFullCeilingServesTheGlass(t *testing.T) {
	s, _ := iceTestService(t, &Config{IceDispenseMaxSec: 0.05})
	res, err := s.dwellUntilFull(context.Background(), context.Background(), readings(false))
	if err != nil {
		t.Errorf("dwellUntilFull at the ceiling returned %v, want nil — the order must not fail over it", err)
	}
	if !res.timedOut {
		t.Error("dwellUntilFull did not report the ceiling, so the counter and the announcement never fire")
	}
}

func TestDwellUntilFullCancels(t *testing.T) {
	for _, tc := range []string{"ctx", "cancelCtx"} {
		t.Run(tc, func(t *testing.T) {
			s, _ := iceTestService(t, &Config{IceDispenseMaxSec: 5})
			ctx, cancelCtx := context.Background(), context.Background()
			var cancel context.CancelFunc
			if tc == "ctx" {
				ctx, cancel = context.WithCancel(ctx)
			} else {
				cancelCtx, cancel = context.WithCancel(cancelCtx)
			}
			go func() {
				time.Sleep(10 * time.Millisecond)
				cancel()
			}()
			_, err := s.dwellUntilFull(ctx, cancelCtx, readings(false))
			if err == nil {
				t.Fatal("dwellUntilFull returned nil on cancel, want an error")
			}
		})
	}
}

func TestDwellUntilFullFallsBackToFixedDwell(t *testing.T) {
	s, _ := iceTestService(t, &Config{IceDispenseMaxSec: 5, IceDispenseSec: 0.05})
	var calls int
	var mu sync.Mutex
	measure := func(context.Context) (icevision.Measurement, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		return icevision.Measurement{}, errors.New("camera is down")
	}
	start := time.Now()
	res, err := s.dwellUntilFull(context.Background(), context.Background(), measure)
	if err != nil {
		t.Fatalf("dwellUntilFull: %v", err)
	}
	if res.timedOut {
		t.Error("the fixed-dwell fallback reported a timeout, which would bump the counter for a dispense that completed")
	}
	if elapsed := time.Since(start); elapsed >= secondsToDuration(5) {
		t.Errorf("took %s — it rode to the ceiling instead of falling back", elapsed)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != iceVisionMaxErrors {
		t.Errorf("measured %d times, want %d — it should stop measuring once vision is written off", calls, iceVisionMaxErrors)
	}
}

func TestDwellUntilFullRecoversFromOneError(t *testing.T) {
	s, _ := iceTestService(t, nil)
	var i int
	var mu sync.Mutex
	measure := func(context.Context) (icevision.Measurement, error) {
		mu.Lock()
		defer mu.Unlock()
		i++
		switch i {
		case 1, 3:
			return icevision.Measurement{}, errors.New("transient")
		case 2, 4, 5:
			return icevision.Measurement{Contrast: icevision.Reading{Row: 570, Step: 40, Found: true}}, nil
		}
		return icevision.Measurement{}, nil
	}
	if _, err := s.dwellUntilFull(context.Background(), context.Background(), measure); err != nil {
		t.Fatalf("dwellUntilFull: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if i < 6 {
		t.Errorf("stopped after %d readings — an error between sightings should not end the dispense", i)
	}
}

func TestPulseIcePinAlwaysClosesThePin(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cfg     *Config
		cancel  bool
		wantErr bool
	}{
		{name: "fixed dwell", cfg: &Config{}},
		{name: "watched dispense", cfg: &Config{IceVisionEnabled: true, IceDispenseMaxSec: 0.05}},
		{name: "cancelled fixed dwell", cfg: &Config{IceDispenseSec: 5}, cancel: true, wantErr: true},
		{name: "cancelled watched dispense", cfg: &Config{IceVisionEnabled: true, IceDispenseMaxSec: 5}, cancel: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, pin := iceTestService(t, tc.cfg)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				go func() {
					time.Sleep(10 * time.Millisecond)
					cancel()
				}()
			}
			err := s.pulseIcePin(ctx, context.Background())
			if tc.wantErr && err == nil {
				t.Error("pulseIcePin returned nil on cancel, want an error")
			}
			if !tc.wantErr && err != nil {
				t.Errorf("pulseIcePin: %v", err)
			}
			got := pin.history()
			if len(got) != 2 || !got[0] || got[1] {
				t.Fatalf("pin sets = %v, want [true false] — the pin must be driven HIGH then LOW on every path", got)
			}
		})
	}
}

func TestPulseIcePinClosesAfterAFailedOpen(t *testing.T) {
	s, pin := iceTestService(t, &Config{IceDispenseSec: 0.01})
	pin.failHigh = errors.New("response lost")

	if err := s.pulseIcePin(context.Background(), context.Background()); err == nil {
		t.Fatal("pulseIcePin returned nil when the pin could not be opened, want an error")
	}
	if got := pin.history(); len(got) != 2 || !got[0] || got[1] {
		t.Errorf("pin sets = %v, want [true false] — a failed open must still drive the pin LOW", got)
	}
}

func TestPulseIcePinReportsAFailedClose(t *testing.T) {
	s, pin := iceTestService(t, &Config{IceDispenseSec: 0.01})
	pin.fail = errors.New("board is gone")
	if err := s.pulseIcePin(context.Background(), context.Background()); err == nil {
		t.Error("pulseIcePin returned nil when the pin could not be set, want an error")
	}
}

func TestCloseDrivesThePinLow(t *testing.T) {
	s, pin := iceTestService(t, nil)
	_, s.lease.cancelFunc = context.WithCancel(context.Background())
	s.queueStop = make(chan struct{})
	if err := s.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	got := pin.history()
	if len(got) != 1 || got[0] {
		t.Errorf("pin sets = %v, want [false] — Close must drive the ice pin LOW", got)
	}
}

func countingReadings(found ...bool) (func(context.Context) (icevision.Measurement, error), func() int) {
	var mu sync.Mutex
	var calls int
	inner := readings(found...)
	return func(ctx context.Context) (icevision.Measurement, error) {
			mu.Lock()
			calls++
			mu.Unlock()
			return inner(ctx)
		}, func() int {
			mu.Lock()
			defer mu.Unlock()
			return calls
		}
}

func TestDwellUntilFullDefersItsReporting(t *testing.T) {
	dir := t.TempDir()
	s, _ := iceTestService(t, &Config{SaveMotionRequestsDir: dir})
	ctx := icevision.WithFrameSaving(context.Background())
	frame := loadFixture(t, "fill_40.jpg")
	var i int
	measure := func(context.Context) (icevision.Measurement, error) {
		i++
		return icevision.Measurement{Contrast: icevision.Reading{Row: 570, Step: 40, Found: i <= 2}, Frame: frame}, nil
	}

	res, err := s.dwellUntilFull(ctx, context.Background(), measure)
	if err != nil {
		t.Fatalf("dwellUntilFull: %v", err)
	}
	if wrote := savedFrames(t, dir); len(wrote) != 0 {
		t.Errorf("the loop wrote %v before returning, while the pin was still open", wrote)
	}

	s.reportIceDispense(ctx, res)
	if wrote := savedFrames(t, dir); len(wrote) != 1 {
		t.Errorf("reportIceDispense wrote %d frames, want 1", len(wrote))
	}
}

func TestDwellUntilFullReportsHowItEnded(t *testing.T) {
	frame := loadFixture(t, "fill_40.jpg")
	seen := func(found bool) icevision.Measurement {
		return icevision.Measurement{Contrast: icevision.Reading{Row: 570, Step: 40, Found: found}, Frame: frame}
	}

	for _, tc := range []struct {
		name     string
		outcome  string
		wantNote bool
		compare  bool
		measure  func(cancel context.CancelFunc) func(context.Context) (icevision.Measurement, error)
	}{
		{"stopped", "stopped", false, true, func(context.CancelFunc) func(context.Context) (icevision.Measurement, error) {
			var i int
			return func(context.Context) (icevision.Measurement, error) { i++; return seen(i <= 2), nil }
		}},
		{"ceiling", "timeout", false, true, func(context.CancelFunc) func(context.Context) (icevision.Measurement, error) {
			return func(context.Context) (icevision.Measurement, error) { return seen(false), nil }
		}},
		{"camera gives out", "vision_fallback", true, false, func(context.CancelFunc) func(context.Context) (icevision.Measurement, error) {
			var i int
			return func(context.Context) (icevision.Measurement, error) {
				if i++; i == 1 {
					return seen(false), nil
				}
				return icevision.Measurement{}, errors.New("camera is down")
			}
		}},
		{"cancelled mid-run", "cancelled", true, false, func(cancel context.CancelFunc) func(context.Context) (icevision.Measurement, error) {
			var i int
			return func(context.Context) (icevision.Measurement, error) {
				if i++; i == 2 {
					cancel()
				}
				return seen(false), nil
			}
		}},
	} {
		s, _ := iceTestService(t, &Config{IceDispenseMaxSec: 0.05})
		ctx, cancel := context.WithCancel(context.Background())
		res, _ := s.dwellUntilFull(ctx, context.Background(), tc.measure(cancel))
		cancel()
		if res.outcome != tc.outcome {
			t.Errorf("%s: outcome %q, want %q", tc.name, res.outcome, tc.outcome)
		}
		if gotNote := res.note != ""; gotNote != tc.wantNote {
			t.Errorf("%s: note %q, want one: %v", tc.name, res.note, tc.wantNote)
		}
		if res.compare != tc.compare {
			t.Errorf("%s: compare=%v, want %v — the shadow comparison only means something where the measurement ran to an answer",
				tc.name, res.compare, tc.compare)
		}
	}
}

func TestDwellUntilFullCapsAfterTheFirstSighting(t *testing.T) {
	s, _ := iceTestService(t, &Config{IceDispenseMaxSec: 5, IceAfterFirstSeenMaxSec: 0.05})
	start := time.Now()
	res, err := s.dwellUntilFull(context.Background(), context.Background(), readings(false, true))
	if err != nil {
		t.Fatalf("dwellUntilFull: %v", err)
	}
	if res.outcome != "surface_cap" || !res.cappedAfterFirstSeen {
		t.Errorf("outcome %q capped=%v, want surface_cap true", res.outcome, res.cappedAfterFirstSeen)
	}
	if !res.timedOut || !res.sawSurface {
		t.Errorf("timedOut=%v sawSurface=%v, want true true — the cap must still announce and count", res.timedOut, res.sawSurface)
	}
	if elapsed := time.Since(start); elapsed >= secondsToDuration(5) {
		t.Errorf("took %s — it rode the absolute ceiling instead of the cap", elapsed)
	}
}

func TestDwellUntilFullCapRunsFromTheSighting(t *testing.T) {
	s, _ := iceTestService(t, &Config{IceDispenseMaxSec: 5, IceAfterFirstSeenMaxSec: 0.08, IceCheckIntervalSec: 0.01})
	measure, calls := countingReadings(false, false, false, false, false, false, false, false, false, false, true)
	res, err := s.dwellUntilFull(context.Background(), context.Background(), measure)
	if err != nil {
		t.Fatalf("dwellUntilFull: %v", err)
	}
	if !res.sawSurface {
		t.Fatalf("never saw a surface after %d readings — the cap fired before ice arrived", calls())
	}
	if res.outcome != "surface_cap" {
		t.Errorf("outcome %q, want surface_cap", res.outcome)
	}
	if res.firstSeen < secondsToDuration(0.08) {
		t.Errorf("first seen at %s, want after the %v cap — the test no longer covers a late sighting",
			res.firstSeen, secondsToDuration(0.08))
	}
}

func TestDwellUntilFullCapLeavesTheNormalStopAlone(t *testing.T) {
	s, _ := iceTestService(t, &Config{IceAfterFirstSeenMaxSec: 5})
	res, err := s.dwellUntilFull(context.Background(), context.Background(),
		readings(false, false, true, true, false, false))
	if err != nil {
		t.Fatalf("dwellUntilFull: %v", err)
	}
	if res.outcome != "stopped" || res.timedOut {
		t.Errorf("outcome %q timedOut=%v, want stopped false", res.outcome, res.timedOut)
	}
}

func TestBrightnessShadowNeverDecides(t *testing.T) {
	contrast := []bool{false, false, true, true, false, false}
	for _, tc := range []struct {
		name    string
		measure func(context.Context) (icevision.Measurement, error)
	}{
		{"shadow off", readings(contrast...)},
		{"shadow stopping immediately", shadowReadings(contrast, []bool{true}, 500)},
		{"shadow never seeing anything", shadowReadings(contrast, []bool{false}, 0)},
	} {
		s, _ := iceTestService(t, &Config{IceBrightnessThresh: 132})
		res, err := s.dwellUntilFull(context.Background(), context.Background(), tc.measure)
		if err != nil {
			t.Fatalf("%s: dwellUntilFull: %v", tc.name, err)
		}
		if res.timedOut || !res.sawSurface {
			t.Errorf("%s: timedOut=%v sawSurface=%v, want false true — the shadow changed the outcome",
				tc.name, res.timedOut, res.sawSurface)
		}
	}
}

func TestValidateIceVisionRejectsSilentGeometry(t *testing.T) {
	for _, tc := range []struct {
		name  string
		mutfn func(*Config)
		want  string
	}{
		{"transposed x pair", func(c *Config) { c.IceROIX0, c.IceROIX1 = 910, 700 }, "ice_roi_x0"},
		{"stop row above the window", func(c *Config) { c.IceStopRowPx = 10 }, "ice_stop_row_px"},
		{"band bottom inside the window", func(c *Config) { c.IceROIY1 = 600 }, "ice_roi_y1"},
		{"negative contrast", func(c *Config) { c.IceMinContrast = -1 }, "must not be negative"},
		{"negative stop row", func(c *Config) { c.IceStopRowPx = -565 }, "must not be negative"},
		{"min dwell past the ceiling", func(c *Config) { c.IceDispenseMinSec, c.IceDispenseMaxSec = 40, 30 }, "ice_dispense_min_sec"},
		// A cap inside one poll ends every dispense on the tick after ice appears.
		{"cap at the poll interval", func(c *Config) { c.IceAfterFirstSeenMaxSec, c.IceCheckIntervalSec = 0.5, 0.5 }, "ice_after_first_seen_max_sec"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validCanServeIcedConfig()
			tc.mutfn(cfg)
			_, _, err := cfg.Validate("path")
			if err == nil {
				t.Fatalf("Validate accepted %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

func TestCheckIceLevelRegisteredWithIced(t *testing.T) {
	iced := (&beanjaminCoffee{cfg: &Config{CanServeIced: true}}).actionFuncs()
	if _, ok := iced["check_ice_level"]; !ok {
		t.Error("check_ice_level is not registered on an iced machine")
	}
	plain := (&beanjaminCoffee{cfg: &Config{}}).actionFuncs()
	if _, ok := plain["check_ice_level"]; ok {
		t.Error("check_ice_level is registered on a machine that cannot serve iced drinks")
	}
}

func TestValidateIceVisionAppliesWithoutIced(t *testing.T) {
	cfg := validBaseConfig()
	cfg.IceROIX0, cfg.IceROIX1 = 910, 700

	_, _, err := cfg.Validate("path")
	if err == nil {
		t.Fatal("Validate accepted a transposed ice band on a machine without can_serve_iced")
	}
	if !strings.Contains(err.Error(), "ice_roi_x0") {
		t.Errorf("error %q does not mention ice_roi_x0", err)
	}
}

func TestValidateIceVisionAcceptsDefaults(t *testing.T) {
	if _, _, err := validCanServeIcedConfig().Validate("path"); err != nil {
		t.Fatalf("Validate rejected the defaults: %v", err)
	}
	p := iceVisionParams(&Config{})
	b := p.Band()
	if b.Y0+b.Window != p.StopRow() {
		t.Errorf("band top %d + window %d = %d, want the stop row %d", b.Y0, b.Window, b.Y0+b.Window, p.StopRow())
	}
	if b.Y0+2*b.Window >= b.Y1 {
		t.Errorf("band y %d..%d cannot reach the stop row with window %d", b.Y0, b.Y1, b.Window)
	}
}

func TestReportIceDispenseDuringAnOrder(t *testing.T) {
	dir := t.TempDir()
	s, _ := iceTestService(t, &Config{SaveMotionRequestsDir: dir})
	s.queue.Enqueue(order.Order{ID: "oid"})
	if _, ok := s.queue.Start(); !ok {
		t.Fatal("Start found nothing to make")
	}

	s.reportIceDispense(context.Background(), iceDwellResult{
		outcome: "stopped",
		frame:   icevision.Measurement{Frame: loadFixture(t, "fill_40.jpg")},
	})
	wrote, err := filepath.Glob(filepath.Join(dir, "tag=oid", "tag=ice_dispense", "tag=ice_stopped", "*_ice_dispense.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if len(wrote) != 1 {
		t.Errorf("an order's dispense wrote %d frames, want 1", len(wrote))
	}
}
