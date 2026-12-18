package coffee

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/components/sensor"
	toggleswitch "go.viam.com/rdk/components/switch"
	"go.viam.com/rdk/resource"
	"go.viam.com/rdk/services/vision"
	"go.viam.com/rdk/spatialmath"
	"go.viam.com/rdk/utils"

	"beanjamin/coffee/geom"
)

// The diagnostic scan: after a keep-alive purge the arm, still holding the
// portafilter, visits a list of viewpoints, saves a frame at each and counts what
// the configured vision services detect there, then goes home and publishes one
// reading to the diagnostics sensor. An order that arrives mid-scan stops it
// between moves (a move in flight finishes; detections are cut off at once), and
// the reading goes out with what was measured so far.

const (
	stepDiagnosticScan = "Diagnostic scan"

	// scanSettlePause lets the arm-mounted camera stop shaking before a frame.
	scanSettlePause = 500 * time.Millisecond
	scanHomeTimeout = time.Minute

	scanInterruptedByOrder    = "order"
	scanInterruptedByTimeout  = "timeout"
	scanInterruptedByOperator = "operator"
	scanInterruptedByArm      = "arm_error"
)

// diagnosticsSink is the viam:beanjamin:diagnostics-sensor, as the coffee
// service sees it.
type diagnosticsSink interface {
	PushDiagnosticReading(map[string]any)
}

// scanPreemptor lets an incoming order stop the scan that holds the arm.
type scanPreemptor struct {
	mu        sync.Mutex
	cancel    context.CancelFunc
	preempted bool
}

// begin returns a context that preempt cancels, and the func that ends the
// preemptible stretch.
func (p *scanPreemptor) begin(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	p.mu.Lock()
	p.cancel, p.preempted = cancel, false
	p.mu.Unlock()
	return ctx, func() {
		p.mu.Lock()
		p.cancel = nil
		p.mu.Unlock()
		cancel()
	}
}

// preempt stops a running scan; it reports whether one was running.
func (p *scanPreemptor) preempt() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancel == nil {
		return false
	}
	p.preempted = true
	p.cancel()
	return true
}

func (p *scanPreemptor) wasPreempted() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.preempted
}

// scanStop is one viewpoint of a scan.
type scanStop struct {
	name   string
	sw     toggleswitch.Switch
	pose   string
	metric string
	// detect returns the world centroids of what the stop sees; nil for a
	// frame-only stop.
	detect func(ctx context.Context) ([]r3.Vector, error)
}

type scanOps struct {
	move  func(ctx context.Context, sw toggleswitch.Switch, pose string) error
	frame func(ctx context.Context, st scanStop)
}

type scanOutcome struct {
	metrics map[string]int
	errors  map[string]string
	done    int
	// stopped means not every stop was visited.
	stopped bool
	// armFault means a move failed after it was committed, so where the arm is
	// is unknown.
	armFault bool
}

// runScanStops visits stops in order. moveCtx carries the moves, so a
// preemption never cuts one short; scanCtx carries everything else and is
// checked before each move. A metric is reported only when every stop feeding
// it was measured: a count from half its viewpoints would read as a shortage.
func runScanStops(moveCtx, scanCtx context.Context, stops []scanStop, ops scanOps) scanOutcome {
	out := scanOutcome{metrics: map[string]int{}, errors: map[string]string{}}
	want := map[string]int{}
	for _, st := range stops {
		if st.detect != nil {
			want[st.metric]++
		}
	}
	measured := map[string]int{}
	points := map[string][]r3.Vector{}

	for _, st := range stops {
		if scanCtx.Err() != nil {
			out.stopped = true
			break
		}
		if err := ops.move(moveCtx, st.sw, st.pose); err != nil {
			out.errors[st.name] = err.Error()
			if !planningFailedBeforeCommit(err) {
				out.stopped, out.armFault = true, true
				break
			}
			continue
		}
		if scanCtx.Err() != nil {
			out.stopped = true
			break
		}
		ops.frame(scanCtx, st)
		if st.detect != nil {
			pts, err := st.detect(scanCtx)
			if err != nil {
				if scanCtx.Err() != nil {
					out.stopped = true
					break
				}
				out.errors[st.name] = "detect: " + err.Error()
			} else {
				measured[st.metric]++
				points[st.metric] = append(points[st.metric], pts...)
			}
		}
		out.done++
	}

	for metric, n := range want {
		if measured[metric] == n {
			out.metrics[metric] = len(geom.MergeNearbyCentroids(points[metric], observeDedupMm))
		}
	}
	return out
}

// scanStops lists the scan's viewpoints: the cup and glass observe poses first,
// then the configured ones. Failing to list a switch's poses costs its metric,
// not the scan.
func (s *beanjaminCoffee) scanStops(ctx context.Context) ([]scanStop, map[string]string) {
	d := s.cfg.DiagnosticScan
	var stops []scanStop
	errs := map[string]string{}

	containers := []struct {
		on     bool
		metric string
		sw     toggleswitch.Switch
		vis    vision.Service
	}{
		{d.CountCups, metricCupsAvailable, s.cameraObserveSw, s.cupVision},
		{d.CountGlasses, metricGlassesAvailable, s.glassObserveSw, s.glassVision},
	}
	for _, c := range containers {
		if !c.on {
			continue
		}
		names, err := s.observationPoseNames(ctx, c.sw)
		if err != nil {
			errs[c.metric] = err.Error()
			continue
		}
		for _, name := range names {
			stops = append(stops, scanStop{name: name, sw: c.sw, pose: name, metric: c.metric, detect: s.worldCentroids(c.vis)})
		}
	}

	for _, vp := range d.Viewpoints {
		st := scanStop{name: vp.Pose, sw: s.scanSw, pose: vp.Pose, metric: vp.Metric}
		if vp.VisionServiceName != "" {
			st.detect = s.worldCentroids(s.scanVision[vp.VisionServiceName])
		}
		stops = append(stops, st)
	}
	return stops, errs
}

// worldCentroids detects with vis from where the arm stands and returns each
// object's centre in world coordinates, so the same object seen from two
// viewpoints merges into one.
func (s *beanjaminCoffee) worldCentroids(vis vision.Service) func(context.Context) ([]r3.Vector, error) {
	return func(ctx context.Context) ([]r3.Vector, error) {
		if vis == nil {
			return nil, errors.New("vision service not available")
		}
		objects, err := detectObjects(ctx, vis, s.logger)
		if err != nil {
			return nil, err
		}
		if len(objects) == 0 {
			return nil, nil
		}
		fs, fsInputs, err := s.armOnlyInputs(ctx)
		if err != nil {
			return nil, err
		}
		camToWorld, err := geom.CameraToWorldPose(fs, fsInputs, s.cupCameraName)
		if err != nil {
			return nil, err
		}
		var pts []r3.Vector
		for _, obj := range objects {
			if obj.Geometry == nil {
				s.logger.Warnf("diagnostic scan: a detection has no geometry; not counted")
				continue
			}
			local := obj.Geometry.Pose().Point()
			pts = append(pts, spatialmath.Compose(camToWorld, spatialmath.NewPoseFromPoint(local)).Point())
		}
		return pts, nil
	}
}

// diagnosticScan runs one scan on the arm the caller holds and publishes its
// reading. It never fails: whatever went wrong is in the reading.
func (s *beanjaminCoffee) diagnosticScan(ctx, cancelCtx context.Context, trigger string) map[string]any {
	d := s.cfg.DiagnosticScan
	started := time.Now()
	id := "scan_" + started.UTC().Format("20060102T150405")

	scanCtx, endPreemptible := s.scanPreempt.begin(ctx)
	defer endPreemptible()
	scanCtx, cancelTimeout := context.WithTimeout(scanCtx, d.timeout())
	defer cancelTimeout()

	out := scanOutcome{metrics: map[string]int{}, errors: map[string]string{}}
	planned := 0
	interruptedBy := ""
	if n := s.queue.Len(); n > 0 {
		s.logger.Infof("diagnostic scan: skipped — %d order(s) waiting", n)
		interruptedBy = scanInterruptedByOrder
		out.stopped = true
	} else {
		s.setStep(stepDiagnosticScan)
		stops, listErrs := s.scanStops(scanCtx)
		planned = len(stops)
		s.logger.Infof("diagnostic scan %s: %d viewpoint(s)", id, planned)
		out = runScanStops(ctx, scanCtx, stops, scanOps{
			move: func(ctx context.Context, sw toggleswitch.Switch, pose string) error {
				return s.executeStep(ctx, cancelCtx, Step{PoseName: pose, PoseSwitch: sw, Pause: scanSettlePause})
			},
			frame: func(ctx context.Context, st scanStop) { s.saveScanFrame(ctx, id, st.name) },
		})
		for k, v := range listErrs {
			out.errors[k] = v
		}
		switch {
		case cancelCtx.Err() != nil:
			interruptedBy = scanInterruptedByOperator
		case s.scanPreempt.wasPreempted():
			interruptedBy = scanInterruptedByOrder
		case out.armFault:
			interruptedBy = scanInterruptedByArm
		case out.stopped && errors.Is(scanCtx.Err(), context.DeadlineExceeded):
			interruptedBy = scanInterruptedByTimeout
		}
		if interruptedBy == scanInterruptedByOrder {
			s.logger.Infof("diagnostic scan %s: stopped for an order after %d/%d viewpoint(s)", id, out.done, planned)
		}
		if cancelCtx.Err() == nil && planned > 0 {
			homeCtx, cancel := context.WithTimeout(ctx, scanHomeTimeout)
			if err := s.executeStep(homeCtx, cancelCtx, Step{PoseName: filterPoseHome, PoseSwitch: s.filterSw}); err != nil {
				s.logger.Warnf("diagnostic scan %s: returning home: %v", id, err)
				out.errors["home"] = err.Error()
			}
			cancel()
		}
	}

	reading := scanReading(id, trigger, started, time.Now(), planned, out, interruptedBy)
	s.logger.Infof("diagnostic scan %s: %v", id, reading)
	if s.diagnostics != nil {
		s.diagnostics.PushDiagnosticReading(reading)
	}
	return reading
}

func scanReading(id, trigger string, started, ended time.Time, planned int, out scanOutcome, interruptedBy string) map[string]any {
	errs := make(map[string]any, len(out.errors))
	for k, v := range out.errors {
		errs[k] = v
	}
	r := map[string]any{
		"scan_id":            id,
		"trigger":            trigger,
		"scan_complete":      !out.stopped,
		"interrupted_by":     interruptedBy,
		"started_at":         started.UTC().Format(time.RFC3339Nano),
		"ended_at":           ended.UTC().Format(time.RFC3339Nano),
		"duration_ms":        float64(ended.Sub(started).Milliseconds()),
		"viewpoints_planned": float64(planned),
		"viewpoints_done":    float64(out.done),
		"errors":             errs,
	}
	for k, v := range out.metrics {
		r[k] = float64(v)
	}
	return r
}

// wireDiagnosticScan resolves diagnostic_scan's dependencies.
func (s *beanjaminCoffee) wireDiagnosticScan(deps resource.Dependencies) error {
	d := s.cfg.DiagnosticScan
	if d == nil {
		return nil
	}
	sen, err := sensor.FromProvider(deps, d.SensorName)
	if err != nil {
		return fmt.Errorf("diagnostic_scan.sensor_name %q: %w", d.SensorName, err)
	}
	sink, ok := sen.(diagnosticsSink)
	if !ok {
		return fmt.Errorf("diagnostic_scan.sensor_name %q must be model viam:beanjamin:diagnostics-sensor", d.SensorName)
	}
	s.diagnostics = sink
	if d.PoseSwitcherName != "" {
		if s.scanSw, err = switchDep(deps, "diagnostic_scan.pose_switcher_name", d.PoseSwitcherName); err != nil {
			return err
		}
	}
	s.scanVision = map[string]vision.Service{}
	for _, vp := range d.Viewpoints {
		if vp.VisionServiceName == "" || s.scanVision[vp.VisionServiceName] != nil {
			continue
		}
		vis, err := vision.FromProvider(deps, vp.VisionServiceName)
		if err != nil {
			return fmt.Errorf("diagnostic_scan viewpoint %q: vision service %q: %w", vp.Pose, vp.VisionServiceName, err)
		}
		s.scanVision[vp.VisionServiceName] = vis
	}
	s.logger.Infof("diagnostic scan: on — %d viewpoint(s), cups %v, glasses %v, reporting to %q",
		len(d.Viewpoints), d.CountCups, d.CountGlasses, d.SensorName)
	return nil
}

// preemptDiagnosticScan stops a running scan so a new order gets the arm.
func (s *beanjaminCoffee) preemptDiagnosticScan() {
	if s.scanPreempt.preempt() {
		s.logger.Infof("diagnostic scan: an order arrived — stopping the scan")
	}
}

// runDiagnosticScanCommand runs a scan on request ({"diagnostic_scan": true}).
func (s *beanjaminCoffee) runDiagnosticScanCommand(ctx context.Context) (map[string]any, error) {
	if s.cfg.DiagnosticScan == nil {
		return nil, errors.New("diagnostic_scan is not configured")
	}
	cancelCtx, err := s.lease.claimManual("diagnostic scan")
	if err != nil {
		return nil, err
	}
	defer s.lease.release()
	defer s.startDirectRun(ctx, cancelCtx, "diagnostic scan")()
	defer s.setStep("")
	if err := s.speaker.SayAlways(ctx, diagnosticScanAnnouncement); err != nil {
		s.logger.Warnf("diagnostic scan: announcement failed: %v", err)
	}
	select {
	case <-time.After(keepAlivePurgeWarningDelay):
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-cancelCtx.Done():
		return nil, errors.New("diagnostic scan: cancelled during the warning")
	}
	return s.diagnosticScan(ctx, cancelCtx, "manual"), nil
}

const diagnosticScanAnnouncement = "Heads up — I'm about to move to look around the station. Please stand clear."

const scanFrameJPEGQuality = 90

// saveScanFrame writes the arm camera's colour frame under
// save_motion_requests_dir, tagged by scan and viewpoint so the data page can
// filter them. Debugging output: failures are logged, never returned.
func (s *beanjaminCoffee) saveScanFrame(ctx context.Context, scanID, viewpoint string) {
	dir := s.cfg.SaveMotionRequestsDir
	if dir == "" || s.srcCamera == nil {
		return
	}
	data, err := s.scanFrameJPEG(ctx)
	if err != nil {
		s.logger.Warnf("diagnostic scan %s: frame at %q: %v", scanID, viewpoint, err)
		return
	}
	tagDir := filepath.Join(dir, "tag=diagnostic_scan", "tag="+scanID, "tag=viewpoint_"+viewpoint)
	if err := os.MkdirAll(tagDir, 0o755); err != nil {
		s.logger.Warnf("diagnostic scan %s: frame at %q: %v", scanID, viewpoint, err)
		return
	}
	name := filepath.Join(tagDir, fmt.Sprintf("%s_%s.jpg", time.Now().Format("20060102_150405.000"), viewpoint))
	if err := os.WriteFile(name, data, 0o600); err != nil {
		s.logger.Warnf("diagnostic scan %s: frame at %q: %v", scanID, viewpoint, err)
		return
	}
	s.logger.Debugf("diagnostic scan %s: saved %s", scanID, name)
}

func (s *beanjaminCoffee) scanFrameJPEG(ctx context.Context) ([]byte, error) {
	images, _, err := s.srcCamera.Images(ctx, []string{"color"}, nil)
	if err != nil {
		return nil, err
	}
	if len(images) == 0 {
		return nil, errors.New("camera returned no images")
	}
	img := &images[0]
	for i := range images {
		if images[i].SourceName == "color" {
			img = &images[i]
			break
		}
	}
	if img.MimeType() == utils.MimeTypeJPEG {
		return img.Bytes(ctx)
	}
	decoded, err := img.Image(ctx)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, decoded, &jpeg.Options{Quality: scanFrameJPEGQuality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
