package coffee

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/components/arm/kinematics"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
	"go.viam.com/rdk/testutils/inject"
)

func xarm6FS(t *testing.T) *referenceframe.FrameSystem {
	t.Helper()
	model, err := kinematics.ModelFromName(kinematics.XArm6, "arm")
	if err != nil {
		t.Fatal(err)
	}
	fs := referenceframe.NewEmptyFrameSystem("test")
	if err := fs.AddFrame(model, fs.World()); err != nil {
		t.Fatal(err)
	}
	return fs
}

func armLimitsDegs(t *testing.T, fs *referenceframe.FrameSystem) [][2]float64 {
	t.Helper()
	var out [][2]float64
	for _, l := range fs.Frame("arm").DoF() {
		out = append(out, [2]float64{radToDeg(l.Min), radToDeg(l.Max)})
	}
	return out
}

func TestJointWindowNarrowsACopy(t *testing.T) {
	fs := xarm6FS(t)
	before := armLimitsDegs(t, fs)
	windowed, err := jointWindow{0: {MinDegs: -230, MaxDegs: -60}, 3: {MinDegs: -10, MaxDegs: 10}}.apply(fs, "arm")
	if err != nil {
		t.Fatal(err)
	}
	got := armLimitsDegs(t, windowed)
	for j, want := range map[int][2]float64{0: {max(before[0][0], -230), -60}, 3: {-10, 10}} {
		if d := max(abs(got[j][0]-want[0]), abs(got[j][1]-want[1])); d > 1e-6 {
			t.Errorf("windowed joint %d limits = %v, want %v", j+1, got[j], want)
		}
	}
	if got[1] != before[1] {
		t.Errorf("joint 2 limits = %v, want them untouched (%v)", got[1], before[1])
	}
	if after := armLimitsDegs(t, fs); !slices.Equal(after, before) {
		t.Errorf("the original frame system's limits changed to %v", after)
	}
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func TestJointWindowRefusesAWindowOutsideTheLimits(t *testing.T) {
	if _, err := (jointWindow{1: {MinDegs: 400, MaxDegs: 500}}).apply(xarm6FS(t), "arm"); err == nil {
		t.Error("a window entirely outside the joint's limits was accepted")
	}
	if _, err := (jointWindow{9: {MinDegs: 0, MaxDegs: 1}}).apply(xarm6FS(t), "arm"); err == nil {
		t.Error("a window on a joint the arm doesn't have was accepted")
	}
}

func degs(d ...float64) []referenceframe.Input {
	out := make([]referenceframe.Input, len(d))
	for i, v := range d {
		out[i] = degToRad(v)
	}
	return out
}

func TestJointTurnLimit(t *testing.T) {
	limit := jointTurnLimit{baseDegs: 30, jointDegs: 135}
	start := degs(-150, 28, -46, -216, 75, 191)
	ok := [][]referenceframe.Input{degs(-140, 30, -100, -260, 80, 200), degs(-155, 33, -145, -312, 83, 212)}
	if err := limit.check("ice_lever_hover", start, ok); err != nil {
		t.Errorf("a 96° wrist turn was refused: %v", err)
	}
	unwind := [][]referenceframe.Input{degs(-150, 30, -100, -100, 80, 200), degs(-155, 33, -145, 48, 83, 212)}
	err := limit.check("ice_lever_hover", start, unwind)
	if !errors.Is(err, errMotionPlanning) || !strings.Contains(err.Error(), "joint 4 by 264°") {
		t.Errorf("err = %v, want the 264° J4 unwind refused as a planning failure", err)
	}
	swing := [][]referenceframe.Input{degs(-110, 28, -46, -216, 75, 191)}
	if err := limit.check("x", start, swing); err == nil || !strings.Contains(err.Error(), "joint 1 by 40°") {
		t.Errorf("err = %v, want a 40° base turn refused", err)
	}
}

func TestIceJointWindow(t *testing.T) {
	s := &beanjaminCoffee{cfg: &Config{IceStationBaseJointRangeDegs: &JointLimitDegs{MinDegs: -230, MaxDegs: -60}}}
	home := degs(11, -25, -27, -83, 99, 128)

	station := s.iceJointWindow(home, false)
	if got := station[0]; got != (JointLimitDegs{MinDegs: -230, MaxDegs: -60}) {
		t.Errorf("station base window = %v, want the configured arc", got)
	}
	if got := station[3]; abs(got.MinDegs-(-83-179)) > 1e-9 || abs(got.MaxDegs-(-83+179)) > 1e-9 {
		t.Errorf("station J4 window = %v, want -83±179", got)
	}

	entry := s.iceJointWindow(home, true)
	if got := entry[0]; got.MinDegs != -230 || abs(got.MaxDegs-12) > 1e-9 {
		t.Errorf("entry base window = %v, want the arc widened to the 11° start", got)
	}
}

func TestIceDwellValidation(t *testing.T) {
	if err := validateIceDwell(&Config{IceDwellSec: 5}, ""); err != nil {
		t.Errorf("5 s refused: %v", err)
	}
	if err := validateIceDwell(&Config{IceDwellSec: maxIceDwellSec + 1}, ""); err == nil {
		t.Error("a dwell over the cap was accepted")
	}
}

func TestActionOptions(t *testing.T) {
	s := &beanjaminCoffee{cfg: &Config{CanServeIced: true}, settledScene: &sceneState{}}
	for name, tc := range map[string]struct {
		action string
		opts   actionOptions
		want   string
	}{
		"plan_only on a non-ice action":   {"grind_coffee", actionOptions{planOnly: true}, "plan_only"},
		"dwell on an action with no pull": {"ice_place_glass", actionOptions{iceDwell: time.Second}, "ice_dwell_sec"},
		"dwell over the cap":              {"ice_pull_flap", actionOptions{iceDwell: time.Minute}, "ice_dwell_sec"},
		"with_glass on empty claws":       {"ice_pull_flap", actionOptions{withGlass: true}, "with_glass"},
	} {
		if err := s.checkActionOptions(tc.action, tc.opts); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want a refusal naming %s", name, err, tc.want)
		}
	}
	for _, ok := range []struct {
		action string
		opts   actionOptions
	}{
		{"ice_pull_flap", actionOptions{planOnly: true, iceDwell: time.Second}},
		{"dispense_ice", actionOptions{planOnly: true, withGlass: true, iceDwell: 2 * time.Second}},
		{"ice_regrab_glass", actionOptions{planOnly: true}},
	} {
		if err := s.checkActionOptions(ok.action, ok.opts); err != nil {
			t.Errorf("%s %+v refused: %v", ok.action, ok.opts, err)
		}
	}

	opts, err := parseActionOptions(map[string]any{"plan_only": true, "ice_dwell_sec": 1.5, "with_glass": true})
	if err != nil || !opts.planOnly || !opts.withGlass || opts.iceDwell != 1500*time.Millisecond {
		t.Errorf("parseActionOptions = %+v, %v", opts, err)
	}
	if _, err := parseActionOptions(map[string]any{"ice_dwell_sec": "5"}); err == nil {
		t.Error("a string ice_dwell_sec was accepted")
	}
}

func TestIceActionsRegisteredOnlyWithIcedDrinks(t *testing.T) {
	iced := (&beanjaminCoffee{cfg: &Config{CanServeIced: true}, settledScene: &sceneState{}}).actionFuncs()
	plain := (&beanjaminCoffee{cfg: &Config{}, settledScene: &sceneState{}}).actionFuncs()
	for _, name := range []string{"ice_place_glass", "ice_pull_flap", "ice_regrab_glass", "dispense_ice"} {
		if _, ok := iced[name]; !ok {
			t.Errorf("%s is not registered on an iced machine", name)
		}
		if _, ok := plain[name]; ok {
			t.Errorf("%s is registered on a machine without iced drinks", name)
		}
	}
	for _, gone := range []string{"pulse_ice_pin", "move_to_ice_dispense", "check_ice_level"} {
		if _, ok := iced[gone]; ok {
			t.Errorf("%s is still registered", gone)
		}
	}
}

func TestIceActionPreconditions(t *testing.T) {
	cfg := &Config{CanServeIced: true, IceStationBaseJointRangeDegs: &JointLimitDegs{MinDegs: -230, MaxDegs: -60}}
	for name, tc := range map[string]struct {
		scene  sceneState
		action func(s *beanjaminCoffee) error
		want   string
	}{
		"flap with the portafilter in the claws": {sceneState{}, func(s *beanjaminCoffee) error {
			return s.icePullFlap(context.Background(), context.Background())
		}, "lock_portafilter"},
		"flap with a glass in the claws": {sceneState{filterFrameLocked: true, heldItemAttached: true}, func(s *beanjaminCoffee) error {
			return s.icePullFlap(context.Background(), context.Background())
		}, "empty claws"},
		"dispense with nothing in the claws": {sceneState{filterFrameLocked: true}, func(s *beanjaminCoffee) error {
			return s.dispenseIce(context.Background(), context.Background())
		}, "with_glass"},
		"place with nothing in the claws": {sceneState{filterFrameLocked: true}, func(s *beanjaminCoffee) error {
			return s.icePlaceGlass(context.Background(), context.Background())
		}, "with_glass"},
		"regrab with no glass on the tray": {sceneState{filterFrameLocked: true}, func(s *beanjaminCoffee) error {
			return s.iceRegrabGlass(context.Background(), context.Background())
		}, "ice_place_glass first"},
	} {
		sc := tc.scene
		s := &beanjaminCoffee{cfg: cfg, logger: logging.NewTestLogger(t), settledScene: &sc}
		if err := tc.action(s); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want a refusal mentioning %q", name, err, tc.want)
		}
	}
}

func TestStrandedStateListsTheIceFlap(t *testing.T) {
	s := &beanjaminCoffee{settledScene: &sceneState{iceFlapOpen: true}}
	if got := s.strandedState(); !slices.Contains(got, "ice flap held open") {
		t.Errorf("strandedState = %v, want the ice flap listed", got)
	}
}

func TestProceedClearsTheIceFlap(t *testing.T) {
	s, _, _ := pausedCoffeeWithDirtyWorld(t, nil)
	s.scene().iceFlapOpen = true
	resp, err := s.proceedQueue(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if resp["ice_flap_cleared"] != true {
		t.Errorf("ice_flap_cleared = %v, want true", resp["ice_flap_cleared"])
	}
	if s.scene().iceFlapOpen {
		t.Error("proceed kept the ice flap recorded open")
	}

	resp, err = s.proceedQueue(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp["ice_flap_cleared"]; ok {
		t.Error("ice_flap_cleared reported with the flap already closed")
	}
}

func TestResetWorldClearsTheIceFlap(t *testing.T) {
	s, _, _ := coffeeWithDirtyWorld(t, nil)
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	s.scene().iceFlapOpen = true
	resp, err := s.resetWorld(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if resp["ice_flap_cleared"] != true || s.scene().iceFlapOpen {
		t.Errorf("reset_world: ice_flap_cleared = %v, flap open = %v; want it cleared", resp["ice_flap_cleared"], s.scene().iceFlapOpen)
	}
}

func TestResetFrameSystemKeepsTheIceFlap(t *testing.T) {
	s, _, _ := coffeeWithDirtyWorld(t, nil)
	s.scene().iceFlapOpen = true
	if err := s.resetFrameSystem(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !s.scene().iceFlapOpen {
		t.Error("a frame system refresh forgot that the flap is held open")
	}
}

func TestStatusReportsIcedAvailableFromConfig(t *testing.T) {
	for _, iced := range []bool{true, false} {
		c, _ := newTestCoffee(t, &Config{CanServeIced: iced})
		st, _ := c.Status(context.Background())
		if st["iced_available"] != iced {
			t.Errorf("can_serve_iced=%v: iced_available = %v", iced, st["iced_available"])
		}
		if _, ok := st["iced_unavailable_reason"]; ok {
			t.Error("iced_unavailable_reason is still reported")
		}
	}
}

// The flap station in the tests: an xArm6 whose claws carry a small box, the
// flap's box far from the arm, and the station's poses taken from joint
// positions near each other so every straight move between them plans.
var (
	iceTestHover   = []referenceframe.Input{0.3, -0.4, -0.6, 0, 1.0, 0}
	iceTestEngage  = []referenceframe.Input{0.3, -0.35, -0.65, 0, 1.0, 0}
	iceTestPulled  = []referenceframe.Input{0.3, -0.33, -0.66, 0, 1.0, 0}
	iceTestStartAt = []referenceframe.Input{0.1, -0.4, -0.6, 0, 1.0, 0}
)

func iceTestCoffee(t *testing.T) (*beanjaminCoffee, *fakeArm) {
	t.Helper()
	fs := xarm6FS(t)
	clawsBox, err := spatialmath.NewBox(spatialmath.NewZeroPose(), r3.Vector{X: 10, Y: 10, Z: 10}, componentClaws)
	if err != nil {
		t.Fatal(err)
	}
	claws, err := referenceframe.NewStaticFrameWithGeometry(componentClaws, spatialmath.NewZeroPose(), clawsBox)
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.AddFrame(claws, fs.Frame("arm")); err != nil {
		t.Fatal(err)
	}
	addGripPoint(t, fs)
	leverBox, err := spatialmath.NewBox(spatialmath.NewPoseFromPoint(r3.Vector{X: -2000}), r3.Vector{X: 10, Y: 10, Z: 10}, frameIceMakerLever)
	if err != nil {
		t.Fatal(err)
	}
	lever, err := referenceframe.NewStaticFrameWithGeometry(frameIceMakerLever, spatialmath.NewZeroPose(), leverBox)
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.AddFrame(lever, fs.World()); err != nil {
		t.Fatal(err)
	}

	s := heldGeomService(t, fs)
	s.cfg = &Config{ArmName: "arm", FakeMode: true, CanServeIced: true,
		IceStationBaseJointRangeDegs: &JointLimitDegs{MinDegs: -60, MaxDegs: 60}}
	s.settledScene.filterFrameLocked = true
	f := &fakeArm{at: iceTestStartAt}
	s.arm = f.inject()
	poses := map[string]spatialmath.Pose{
		clawPoseIceLeverHover:  clawsPose(t, fs, iceTestHover),
		clawPoseIceLeverEngage: clawsPose(t, fs, iceTestEngage),
		clawPoseIceLeverPulled: clawsPose(t, fs, iceTestPulled),
	}
	sw := inject.NewSwitch("claws")
	sw.DoFunc = func(_ context.Context, cmd map[string]any) (map[string]any, error) {
		name, _ := cmd["get_pose_by_name"].(string)
		pose, ok := poses[name]
		if !ok {
			return nil, fmt.Errorf("no pose %q", name)
		}
		pt, ov := pose.Point(), pose.Orientation().OrientationVectorDegrees()
		return map[string]any{
			"x": pt.X, "y": pt.Y, "z": pt.Z, "o_x": ov.OX, "o_y": ov.OY, "o_z": ov.OZ, "theta": ov.Theta,
			"component_name": componentClaws,
		}, nil
	}
	s.clawsSw = sw
	return s, f
}

func stepNames(steps []any) []string {
	var out []string
	for _, st := range steps {
		e := st.(map[string]any)
		switch {
		case e["move"] != nil:
			out = append(out, e["move"].(string))
		case e["wait"] != nil:
			out = append(out, fmt.Sprintf("wait %vs", e["wait_sec"]))
		}
	}
	return out
}

func TestPullFlapPlanOnlyMovesNothing(t *testing.T) {
	s, f := iceTestCoffee(t)
	end := s.startRun(context.Background(), context.Background(), "plan only", false)
	dry := &dryRun{arm: "arm"}
	s.run.dry = dry
	ctx := withIceDwell(context.Background(), 1500*time.Millisecond)
	if err := s.icePullFlap(ctx, context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
	if len(f.moves) != 0 {
		t.Errorf("plan_only moved the arm %d times", len(f.moves))
	}
	want := []string{clawPoseIceLeverHover, clawPoseIceLeverEngage, clawPoseIceLeverPulled, "wait 1.5s", clawPoseIceLeverEngage, clawPoseIceLeverHover}
	if got := stepNames(dry.steps); !slices.Equal(got, want) {
		t.Errorf("planned steps = %v, want %v", got, want)
	}
	first := dry.steps[0].(map[string]any)
	if turns, ok := first["max_joint_change_degs"].([]any); !ok || len(turns) != 6 || turns[0].(float64) < 10 {
		t.Errorf("entry move turns = %v, want six joints with the ~11° base turn", first["max_joint_change_degs"])
	}
	if _, ok := first["min_flange_z_mm"].(float64); !ok {
		t.Errorf("entry move reports no min_flange_z_mm: %v", first)
	}
}

func TestPullFlapHoldsTheFlapAndLetsGo(t *testing.T) {
	s, f := iceTestCoffee(t)
	end := s.startRun(context.Background(), context.Background(), "ice_pull_flap", false)
	ctx := withIceDwell(context.Background(), 10*time.Millisecond)
	if err := s.icePullFlap(ctx, context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
	if len(f.moves) != 5 {
		t.Errorf("ran %d moves, want 5 (entry, engage, pull, release, rise)", len(f.moves))
	}
	if s.settledScene.iceFlapOpen {
		t.Error("the flap is still recorded open after the pull")
	}
}

func TestCancelledDwellLeavesTheFlapRecordedOpen(t *testing.T) {
	s, f := iceTestCoffee(t)
	runCtx, cancel := context.WithCancel(context.Background())
	end := s.startRun(context.Background(), runCtx, "ice_pull_flap", false)
	ctx := withIceDwell(context.Background(), 5*time.Second)
	go func() {
		for {
			f.mu.Lock()
			n := len(f.moves)
			f.mu.Unlock()
			if n == 3 {
				time.Sleep(20 * time.Millisecond)
				cancel()
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	if err := s.icePullFlap(ctx, runCtx); err == nil {
		t.Fatal("a cancelled dwell reported success")
	}
	_ = end()
	if len(f.moves) != 3 {
		t.Errorf("ran %d moves, want the arm frozen after the pull (3)", len(f.moves))
	}
	if !s.settledScene.iceFlapOpen || !slices.Contains(s.strandedState(), "ice flap held open") {
		t.Errorf("after a cancel mid-dwell: flap open = %v, stranded = %v; want the flap listed", s.settledScene.iceFlapOpen, s.strandedState())
	}
}

func TestTurnLimitRefusesTheChunkBeforeMoving(t *testing.T) {
	s, f := iceTestCoffee(t)
	end := s.startRun(context.Background(), context.Background(), "ice", false)
	tight := jointTurnLimit{baseDegs: 1, jointDegs: 1}
	err := s.inChunk("ice", func() error {
		return s.iceMove(context.Background(), context.Background(), jointWindow{}, tight,
			Step{PoseName: clawPoseIceLeverHover, PoseSwitch: s.clawsSw})
	})
	_ = end()
	if !errors.Is(err, errMotionPlanning) || !strings.Contains(err.Error(), "refusing it before moving") {
		t.Fatalf("err = %v, want the swing guard's refusal", err)
	}
	if len(f.moves) != 0 {
		t.Errorf("the arm moved %d times after the guard refused the plan", len(f.moves))
	}
}
