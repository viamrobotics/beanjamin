package coffee

import (
	"context"
	"fmt"
	"time"

	"beanjamin/coffee/icevision"
)

const (
	defaultIceDispenseMaxSec       = 60.0
	defaultIceDispenseMinSec       = 2.0
	defaultIceAfterFirstSeenMaxSec = 30.0
	defaultIceCheckIntervalSec     = 0.5
	iceConfirmations               = 2
	iceVisionMaxErrors             = 3
)

func (s *beanjaminCoffee) iceDispenseMaxSec() float64 {
	return orDefault(s.cfg.IceDispenseMaxSec, defaultIceDispenseMaxSec)
}

func (s *beanjaminCoffee) iceDispenseMinSec() float64 {
	return orDefault(s.cfg.IceDispenseMinSec, defaultIceDispenseMinSec)
}

func (s *beanjaminCoffee) iceCheckIntervalSec() float64 {
	return orDefault(s.cfg.IceCheckIntervalSec, defaultIceCheckIntervalSec)
}

func (s *beanjaminCoffee) iceAfterFirstSeenMaxSec() float64 {
	return orDefault(s.cfg.IceAfterFirstSeenMaxSec, defaultIceAfterFirstSeenMaxSec)
}

func iceVisionParams(cfg *Config) icevision.Params {
	return icevision.Params{
		StopRowPx:        cfg.IceStopRowPx,
		ContrastWindow:   cfg.IceContrastWindow,
		MinContrast:      cfg.IceMinContrast,
		ROIX0:            cfg.IceROIX0,
		ROIX1:            cfg.IceROIX1,
		ROIY1:            cfg.IceROIY1,
		BrightnessThresh: cfg.IceBrightnessThresh,
		BrightRun:        cfg.IceBrightRun,
		SaveDir:          cfg.SaveMotionRequestsDir,
	}
}

func validateIceVision(cfg *Config, path string) error {
	for _, f := range []struct {
		name string
		v    float64
	}{
		{"ice_stop_row_px", float64(cfg.IceStopRowPx)},
		{"ice_contrast_window", float64(cfg.IceContrastWindow)},
		{"ice_min_contrast", cfg.IceMinContrast},
		{"ice_roi_x0", float64(cfg.IceROIX0)},
		{"ice_roi_x1", float64(cfg.IceROIX1)},
		{"ice_roi_y1", float64(cfg.IceROIY1)},
		{"ice_dispense_max_sec", cfg.IceDispenseMaxSec},
		{"ice_dispense_min_sec", cfg.IceDispenseMinSec},
		{"ice_after_first_seen_max_sec", cfg.IceAfterFirstSeenMaxSec},
		{"ice_check_interval_sec", cfg.IceCheckIntervalSec},
		{"ice_brightness_thresh", cfg.IceBrightnessThresh},
		{"ice_bright_run", float64(cfg.IceBrightRun)},
	} {
		if f.v < 0 {
			return fmt.Errorf("%s: %s must not be negative, got %v", path, f.name, f.v)
		}
	}

	p := iceVisionParams(cfg)
	b := p.Band()
	if b.X0 >= b.X1 {
		return fmt.Errorf(
			"%s: ice_roi_x0 (%d) must be left of ice_roi_x1 (%d) — a band with no width scans nothing, never sees a surface, and every dispense runs to ice_dispense_max_sec",
			path,
			b.X0,
			b.X1,
		)
	}
	if b.Y0 < 0 {
		return fmt.Errorf(
			"%s: ice_stop_row_px (%d) must be at least ice_contrast_window (%d) — the band opens a full window above the stop row",
			path,
			b.Y0+b.Window,
			b.Window,
		)
	}
	if b.Y0+2*b.Window >= b.Y1 {
		return fmt.Errorf(
			"%s: ice_roi_y1 (%d) must be more than one contrast window (%d) below ice_stop_row_px (%d) — otherwise the ice surface can never be found at the stop row",
			path,
			b.Y1,
			b.Window,
			b.Y0+b.Window,
		)
	}
	if b.MinContrast <= 0 {
		return fmt.Errorf(
			"%s: ice_min_contrast must be greater than 0 — at 0 every frame reports an ice surface and the first check ends the dispense",
			path,
		)
	}
	if maxSec, minSec := orDefault(cfg.IceDispenseMaxSec, defaultIceDispenseMaxSec), orDefault(cfg.IceDispenseMinSec, defaultIceDispenseMinSec); minSec >= maxSec {
		return fmt.Errorf("%s: ice_dispense_min_sec (%v) must be less than ice_dispense_max_sec (%v)", path, minSec, maxSec)
	}
	if capSec, interval := orDefault(cfg.IceAfterFirstSeenMaxSec, defaultIceAfterFirstSeenMaxSec), orDefault(cfg.IceCheckIntervalSec, defaultIceCheckIntervalSec); capSec <= interval {
		return fmt.Errorf(
			"%s: ice_after_first_seen_max_sec (%v) must be more than ice_check_interval_sec (%v) — otherwise the dispense ends on the first poll after ice becomes visible",
			path,
			capSec,
			interval,
		)
	}
	if cfg.IceBrightnessThresh > 0 {
		if cfg.IceBrightnessThresh >= 255 {
			return fmt.Errorf(
				"%s: ice_brightness_thresh (%v) must be below 255 — row brightness is an 8-bit mean, so nothing ever reaches it and the shadow reports no ice on every frame",
				path,
				cfg.IceBrightnessThresh,
			)
		}
		if run := p.ShadowRun(); run > b.Y1-b.Y0 {
			return fmt.Errorf("%s: ice_bright_run (%d) must fit inside the %d-row scan band", path, run, b.Y1-b.Y0)
		}
	}
	return nil
}

func (s *beanjaminCoffee) dwellUntilFull(
	ctx, cancelCtx context.Context, measure func(context.Context) (icevision.Measurement, error),
) (iceDwellResult, error) {
	logger := s.activeOrderLogger()
	params := s.iceVision.Params()
	stopRow := params.StopRow()
	start := time.Now()
	deadline := start.Add(secondsToDuration(s.iceDispenseMaxSec()))
	shadow := params.NewShadow()
	if shadow.On() {
		b := params.Band()
		_, _, first, last := icevision.ScanBand(stopRow, b.Window, b.Y1)
		logger.Infof(
			"dispensing ice: brightness shadow on (threshold %.0f over %d rows, scanning rows %d-%d against the step's %d-%d) — the contrast step still decides",
			s.cfg.IceBrightnessThresh,
			params.ShadowRun(),
			b.Y0,
			b.Y1-params.ShadowRun(),
			first,
			last,
		)
	}
	var sawSurface bool
	var firstSeen time.Duration
	var last icevision.Measurement
	var lastAt time.Duration

	result := func(outcome string, at time.Duration, note string) iceDwellResult {
		return iceDwellResult{
			sawSurface: sawSurface,
			shadow:     shadow,
			stopped:    outcome == "stopped",
			elapsed:    at,
			firstSeen:  firstSeen,
			frame:      last,
			outcome:    outcome,
			note:       note,
		}
	}

	if err := s.waitOrCancel(ctx, cancelCtx, secondsToDuration(s.iceDispenseMinSec())); err != nil {
		return result("cancelled", time.Since(start), ""), err
	}

	var sightings, misses, visionErrors int
	interval := secondsToDuration(s.iceCheckIntervalSec())
	afterFirstSeen := secondsToDuration(s.iceAfterFirstSeenMaxSec())
	for {
		measurement, err := measure(ctx)
		reading := measurement.Contrast
		if err == nil {
			last, lastAt = measurement, time.Since(start)
			shadow.Observe(measurement.Brightness, lastAt, describeContrast(reading, sawSurface, stopRow), logger)
		}
		switch {
		case err != nil:
			visionErrors++
			logger.Warnf("dispensing ice: level check failed (%d of %d before falling back to a fixed dwell): %v",
				visionErrors, iceVisionMaxErrors, err)
			if visionErrors >= iceVisionMaxErrors {
				elapsed := time.Since(start)
				remaining := secondsToDuration(s.iceDispenseSec()) - elapsed
				logger.Warnf("dispensing ice: level checks are failing; falling back to a fixed %s dispense (%s of it already elapsed)",
					secondsToDuration(s.iceDispenseSec()), elapsed.Round(time.Millisecond))
				return result("vision_fallback", elapsed, staleness(lastAt, elapsed)),
					s.waitOrCancel(ctx, cancelCtx, remaining)
			}
		case reading.Found:
			visionErrors, misses = 0, 0
			sightings++
			if !sawSurface && sightings >= iceConfirmations {
				sawSurface, firstSeen = true, time.Since(start)
				logger.Infof("dispensing ice: surface visible at row %d (step %.0f), stop row %d — %s after the pin opened",
					reading.Row, reading.Step, stopRow, firstSeen.Round(time.Millisecond))
			}
		default:
			visionErrors, sightings = 0, 0
			misses++
			if sawSurface && misses >= iceConfirmations {
				elapsed := time.Since(start)
				logger.Infof("dispensing ice: the surface has risen past row %d after %s — closing the pin",
					stopRow, elapsed.Round(time.Millisecond))
				res := result("stopped", elapsed, "")
				res.compare = true
				return res, nil
			}
		}

		elapsed := time.Since(start)
		if !time.Now().Before(deadline) {
			res := result("timeout", elapsed, "")
			res.timedOut, res.compare = true, true
			return res, nil
		}
		if sawSurface && elapsed-firstSeen >= afterFirstSeen {
			logger.Warnf("dispensing ice: %s since the surface first appeared without it passing row %d — closing the pin",
				afterFirstSeen, stopRow)
			res := result("surface_cap", elapsed, "")
			res.timedOut, res.compare, res.cappedAfterFirstSeen = true, true, true
			return res, nil
		}
		if err := s.waitOrCancel(ctx, cancelCtx, interval); err != nil {
			elapsed = time.Since(start)
			return result("cancelled", elapsed, staleness(lastAt, elapsed)), err
		}
	}
}

type iceDwellResult struct {
	timedOut             bool
	sawSurface           bool
	cappedAfterFirstSeen bool

	shadow    *icevision.Shadow
	compare   bool
	stopped   bool
	elapsed   time.Duration
	firstSeen time.Duration

	frame   icevision.Measurement
	outcome string
	note    string
}

func (s *beanjaminCoffee) reportIceDispense(ctx context.Context, res iceDwellResult) {
	if res.outcome == "" {
		return
	}
	if res.compare {
		s.reportShadow(ctx, res.shadow, res.stopped, res.elapsed, res.firstSeen)
	}
	s.iceVision.SaveFrame(s.iceFrameSavingCtx(ctx), s.activeOrderLogger(), s.queue.CurrentID(), res.frame, res.outcome, res.note, res.elapsed)
}

func staleness(takenAt, endedAt time.Duration) string {
	if takenAt <= 0 {
		return ""
	}
	return fmt.Sprintf("last clean frame, %s before the run ended", (endedAt - takenAt).Round(time.Millisecond))
}

func (s *beanjaminCoffee) iceFrameSavingCtx(ctx context.Context) context.Context {
	if !icevision.FramesWanted(ctx, s.queue.CurrentID()) {
		return ctx
	}
	return icevision.WithFrameSaving(context.Background())
}

func describeContrast(r icevision.Reading, sawSurface bool, stopRow int) string {
	switch {
	case r.Found && r.Row > stopRow:
		return fmt.Sprintf("has it at row %d, %d px short", r.Row, r.Row-stopRow)
	case r.Found:
		return fmt.Sprintf("has it at row %d", r.Row)
	case sawSurface:
		return "sees nothing and has already seen ice, so it is about to close the pin"
	default:
		return "sees nothing yet"
	}
}

func (s *beanjaminCoffee) reportShadow(ctx context.Context, shadow *icevision.Shadow, stopped bool, elapsed, firstSeen time.Duration) {
	line, disagreed := shadow.Verdict(stopped, elapsed, firstSeen)
	if line == "" {
		return
	}
	s.activeOrderLogger().Infof("dispensing ice: %s", line)
	if disagreed {
		s.incrementSensorReading(ctx, s.usageSensor, "ice machine", "ice_shadow_disagreements", 1)
	}
}

func (s *beanjaminCoffee) iceDispenseTimedOut(ctx context.Context, res iceDwellResult) {
	logger := s.activeOrderLogger()
	reason := "no ice was ever visible — check the hopper"
	if res.sawSurface {
		reason = "ice was visible but never rose past the stop row"
	}
	limit := fmt.Sprintf("the %v ceiling", secondsToDuration(s.iceDispenseMaxSec()))
	if res.cappedAfterFirstSeen {
		limit = fmt.Sprintf("the %v cap on the time since ice first appeared", secondsToDuration(s.iceAfterFirstSeenMaxSec()))
	}
	logger.Warnf("dispensing ice: hit %s: %s. Serving the glass as it is.", limit, reason)
	if err := s.speaker.Say(ctx, "I couldn't tell when the glass was full, so this one might be light on ice."); err != nil {
		logger.Warnf("dispensing ice: announcing the timeout failed: %v", err)
	}
	s.incrementSensorReading(ctx, s.usageSensor, "ice machine", "ice_dispense_timeouts", 1)
}

func (s *beanjaminCoffee) waitOrCancel(ctx, cancelCtx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		return fmt.Errorf("cancelled during ice dispense: %w", ctx.Err())
	case <-cancelCtx.Done():
		return fmt.Errorf("cancelled during ice dispense")
	}
	return nil
}

func secondsToDuration(sec float64) time.Duration {
	return time.Duration(sec * float64(time.Second))
}

func (s *beanjaminCoffee) closeIcePin() {
	if s.iceBoard == nil {
		return
	}
	pin, err := s.iceBoard.GPIOPinByName(s.icePinName())
	if err != nil {
		s.logger.Warnf("closing the ice pin: get pin %q: %v", s.icePinName(), err)
		return
	}
	if err := pin.Set(context.Background(), false, nil); err != nil {
		s.logger.Warnf("closing the ice pin %q: %v", s.icePinName(), err)
	}
}
