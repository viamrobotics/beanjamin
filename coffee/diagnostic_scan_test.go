package coffee

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/golang/geo/r3"
	toggleswitch "go.viam.com/rdk/components/switch"
)

type fakeScanArm struct {
	moves  []string
	frames []string
	// failMove maps a pose to the error moving there returns.
	failMove map[string]error
	// onMove runs after each successful move, e.g. to preempt mid-scan.
	onMove func(pose string)
}

func (a *fakeScanArm) ops() scanOps {
	return scanOps{
		move: func(_ context.Context, _ toggleswitch.Switch, pose string) error {
			if err := a.failMove[pose]; err != nil {
				return err
			}
			a.moves = append(a.moves, pose)
			if a.onMove != nil {
				a.onMove(pose)
			}
			return nil
		},
		frame: func(_ context.Context, st scanStop) { a.frames = append(a.frames, st.name) },
	}
}

func sees(pts ...r3.Vector) func(context.Context) ([]r3.Vector, error) {
	return func(context.Context) ([]r3.Vector, error) { return pts, nil }
}

func stop(pose, metric string, detect func(context.Context) ([]r3.Vector, error)) scanStop {
	return scanStop{name: pose, pose: pose, metric: metric, detect: detect}
}

func TestRunScanStopsCountsObjectsOnceAcrossViewpoints(t *testing.T) {
	cupA, cupB, cupC := r3.Vector{X: 0}, r3.Vector{X: 200}, r3.Vector{X: 400}
	stops := []scanStop{
		stop("cup_observe", metricCupsAvailable, sees(cupA, cupB)),
		// cupB again, 10 mm off: the second viewpoint sees it too.
		stop("cup_observe_2", metricCupsAvailable, sees(r3.Vector{X: 210}, cupC)),
		stop("return_tray", "return_tray_dirty", sees()),
		stop("grinders", "", nil),
	}
	arm := &fakeScanArm{}
	out := runScanStops(context.Background(), context.Background(), stops, arm.ops())

	if out.stopped || out.armFault || len(out.errors) != 0 {
		t.Fatalf("outcome = %+v, want a clean scan", out)
	}
	if out.done != 4 {
		t.Errorf("done = %d, want 4", out.done)
	}
	if got := out.metrics[metricCupsAvailable]; got != 3 {
		t.Errorf("cups = %d, want 3 (the cup both viewpoints saw counts once)", got)
	}
	if got, ok := out.metrics["return_tray_dirty"]; !ok || got != 0 {
		t.Errorf("return_tray_dirty = %d (reported %v), want 0 reported", got, ok)
	}
	if _, ok := out.metrics[""]; ok {
		t.Errorf("a frame-only viewpoint reported a metric: %v", out.metrics)
	}
	if want := "cup_observe cup_observe_2 return_tray grinders"; strings.Join(arm.frames, " ") != want {
		t.Errorf("frames = %v, want one per viewpoint in order", arm.frames)
	}
}

func TestRunScanStopsPreemptedBetweenMoves(t *testing.T) {
	scanCtx, preempt := context.WithCancel(context.Background())
	defer preempt()
	stops := []scanStop{
		stop("cup_observe", metricCupsAvailable, sees(r3.Vector{})),
		stop("serving_shelf", "serving_shelf_orders", sees(r3.Vector{})),
		stop("return_tray", "return_tray_dirty", sees(r3.Vector{})),
	}
	arm := &fakeScanArm{onMove: func(pose string) {
		if pose == "serving_shelf" {
			preempt()
		}
	}}
	out := runScanStops(context.Background(), scanCtx, stops, arm.ops())

	if !out.stopped {
		t.Fatal("stopped = false, want true after the preemption")
	}
	if want := "cup_observe serving_shelf"; strings.Join(arm.moves, " ") != want {
		t.Errorf("moves = %v, want the move in flight to finish and nothing after", arm.moves)
	}
	if got := out.metrics[metricCupsAvailable]; got != 1 {
		t.Errorf("cups = %d, want 1 (measured before the order came)", got)
	}
	for _, m := range []string{"serving_shelf_orders", "return_tray_dirty"} {
		if _, ok := out.metrics[m]; ok {
			t.Errorf("%s reported after preemption: %v", m, out.metrics)
		}
	}
}

func TestRunScanStopsDropsMetricMissingAViewpoint(t *testing.T) {
	unreachable := fmt.Errorf("plan: %w", errMotionPlanning)
	stops := []scanStop{
		stop("cup_observe", metricCupsAvailable, sees(r3.Vector{})),
		stop("cup_observe_2", metricCupsAvailable, sees(r3.Vector{X: 300})),
		stop("return_tray", "return_tray_dirty", sees(r3.Vector{})),
	}
	arm := &fakeScanArm{failMove: map[string]error{"cup_observe_2": unreachable}}
	out := runScanStops(context.Background(), context.Background(), stops, arm.ops())

	if out.stopped || out.armFault {
		t.Fatalf("outcome = %+v, want the scan to carry on past an unplannable viewpoint", out)
	}
	if _, ok := out.metrics[metricCupsAvailable]; ok {
		t.Errorf("cups reported from half its viewpoints: %v", out.metrics)
	}
	if out.metrics["return_tray_dirty"] != 1 {
		t.Errorf("return_tray_dirty = %v, want 1", out.metrics)
	}
	if !strings.Contains(out.errors["cup_observe_2"], "plan") {
		t.Errorf("errors = %v, want the planning failure under cup_observe_2", out.errors)
	}
}

func TestRunScanStopsStopsOnCommittedMoveFailure(t *testing.T) {
	stops := []scanStop{
		stop("serving_shelf", "serving_shelf_orders", sees()),
		stop("return_tray", "return_tray_dirty", sees()),
	}
	arm := &fakeScanArm{failMove: map[string]error{"serving_shelf": errors.New("arm faulted")}}
	out := runScanStops(context.Background(), context.Background(), stops, arm.ops())

	if !out.stopped || !out.armFault {
		t.Fatalf("outcome = %+v, want stopped with an arm fault", out)
	}
	if len(arm.moves) != 0 {
		t.Errorf("moves = %v, want none after the arm failed", arm.moves)
	}
}

func TestRunScanStopsDetectionFailureCostsItsMetric(t *testing.T) {
	stops := []scanStop{
		stop("serving_shelf", "serving_shelf_orders", func(context.Context) ([]r3.Vector, error) {
			return nil, errors.New("no recent color frame")
		}),
		stop("return_tray", "return_tray_dirty", sees(r3.Vector{})),
	}
	out := runScanStops(context.Background(), context.Background(), stops, (&fakeScanArm{}).ops())

	if out.stopped {
		t.Fatalf("stopped = true, want the scan to carry on past a failed detection")
	}
	if _, ok := out.metrics["serving_shelf_orders"]; ok {
		t.Errorf("serving_shelf_orders reported despite its detection failing: %v", out.metrics)
	}
	if out.metrics["return_tray_dirty"] != 1 {
		t.Errorf("return_tray_dirty = %v, want 1", out.metrics)
	}
}

func TestScanPreemptor(t *testing.T) {
	var p scanPreemptor
	if p.preempt() {
		t.Fatal("preempt with no scan running = true, want false")
	}
	ctx, end := p.begin(context.Background())
	if !p.preempt() {
		t.Fatal("preempt during a scan = false, want true")
	}
	if ctx.Err() == nil || !p.wasPreempted() {
		t.Fatal("preempt didn't cancel the scan's context")
	}
	end()
	if p.preempt() {
		t.Fatal("preempt after the scan ended = true, want false")
	}
	ctx, end = p.begin(context.Background())
	defer end()
	if ctx.Err() != nil || p.wasPreempted() {
		t.Fatal("a new scan inherited the last one's preemption")
	}
}

type fakeDiagnosticsSink struct{ readings []map[string]any }

func (f *fakeDiagnosticsSink) PushDiagnosticReading(r map[string]any) {
	f.readings = append(f.readings, r)
}

func TestDiagnosticScanSkippedWhenAnOrderIsWaiting(t *testing.T) {
	c, _ := newTestCoffee(t, &Config{DiagnosticScan: &DiagnosticScan{SensorName: "diag", CountCups: true}})
	sink := &fakeDiagnosticsSink{}
	c.diagnostics = sink
	if _, err := c.enqueueOrder(context.Background(), map[string]any{"drink": "espresso", "customer_name": "Alice"}); err != nil {
		t.Fatal(err)
	}

	r := c.diagnosticScan(context.Background(), context.Background(), "keepalive")

	if r["scan_complete"] != false || r["interrupted_by"] != scanInterruptedByOrder {
		t.Errorf("reading = %v, want an incomplete scan interrupted by the order", r)
	}
	if len(sink.readings) != 1 {
		t.Fatalf("pushed %d readings, want 1", len(sink.readings))
	}
}

func TestEnqueueOrderPreemptsScan(t *testing.T) {
	c, _ := newTestCoffee(t, nil)
	ctx, end := c.scanPreempt.begin(context.Background())
	defer end()
	if _, err := c.enqueueOrder(context.Background(), map[string]any{"drink": "espresso", "customer_name": "Alice"}); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("an order didn't stop the running scan")
	}
}

func TestEnqueueRejectedOrderLeavesScanRunning(t *testing.T) {
	c, _ := newTestCoffee(t, nil)
	ctx, end := c.scanPreempt.begin(context.Background())
	defer end()
	if _, err := c.enqueueOrder(context.Background(), map[string]any{"drink": "americano", "customer_name": "Alice"}); err == nil {
		t.Fatal("americano with mug drinks off: want a rejection")
	}
	if ctx.Err() != nil {
		t.Fatal("a rejected order stopped the scan")
	}
}

func TestScanReadingFields(t *testing.T) {
	out := scanOutcome{
		metrics: map[string]int{metricCupsAvailable: 4},
		errors:  map[string]string{"cup_observe_2": "unreachable"},
		done:    3,
	}
	started := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	r := scanReading("scan_x", "manual", started, started.Add(90*time.Second), 4, out, "")
	want := map[string]any{
		"scan_id": "scan_x", "trigger": "manual", "scan_complete": true, "interrupted_by": "",
		"duration_ms": 90000.0, "viewpoints_planned": 4.0, "viewpoints_done": 3.0, metricCupsAvailable: 4.0,
	}
	for k, v := range want {
		if r[k] != v {
			t.Errorf("%s = %v, want %v", k, r[k], v)
		}
	}
	if errs, _ := r["errors"].(map[string]any); errs["cup_observe_2"] != "unreachable" {
		t.Errorf("errors = %v", r["errors"])
	}
}

func TestValidateDiagnosticScan(t *testing.T) {
	base := func(d *DiagnosticScan) *Config {
		cfg := validBaseConfig()
		cfg.DiagnosticScan = d
		return cfg
	}
	tray := ScanViewpoint{Pose: "return_tray", VisionServiceName: "tray-vis", Metric: "return_tray_dirty"}
	tests := []struct {
		name    string
		cfg     *Config
		wantErr string
		wantDep string
	}{
		{"off", base(nil), "", ""},
		{"cups only", base(&DiagnosticScan{SensorName: "diag", CountCups: true}), "", "rdk:component:sensor/diag"},
		{"viewpoint", base(&DiagnosticScan{SensorName: "diag", PoseSwitcherName: "scan-poses", Viewpoints: []ScanViewpoint{tray}}), "", "rdk:service:vision/tray-vis"},
		{"no sensor", base(&DiagnosticScan{CountCups: true}), "sensor_name is required", ""},
		{"nothing to scan", base(&DiagnosticScan{SensorName: "diag"}), "nothing to scan", ""},
		{"glasses without iced", base(&DiagnosticScan{SensorName: "diag", CountGlasses: true}), "count_glasses requires can_serve_iced", ""},
		{"viewpoints without switch", base(&DiagnosticScan{SensorName: "diag", Viewpoints: []ScanViewpoint{tray}}), "pose_switcher_name is required", ""},
		{"vision without metric", base(&DiagnosticScan{SensorName: "diag", PoseSwitcherName: "p",
			Viewpoints: []ScanViewpoint{{Pose: "x", VisionServiceName: "v"}}}), "must be set together", ""},
		{"reserved metric", base(&DiagnosticScan{SensorName: "diag", PoseSwitcherName: "p",
			Viewpoints: []ScanViewpoint{{Pose: "x", VisionServiceName: "v", Metric: "scan_id"}}}), "reserved", ""},
		{"bad metric name", base(&DiagnosticScan{SensorName: "diag", PoseSwitcherName: "p",
			Viewpoints: []ScanViewpoint{{Pose: "x", VisionServiceName: "v", Metric: "Return Tray"}}}), "snake_case", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deps, _, err := tt.cfg.Validate("path")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantDep != "" && !strings.Contains(strings.Join(deps, ","), tt.wantDep) {
				t.Errorf("deps = %v, want %q", deps, tt.wantDep)
			}
		})
	}
}
