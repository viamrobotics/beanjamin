package coffee

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"beanjamin/coffee/icelevel"
	"beanjamin/coffee/order"
	"beanjamin/coffee/speech"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/components/arm/kinematics"
	"go.viam.com/rdk/components/camera"
	"go.viam.com/rdk/data"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/resource"
	"go.viam.com/rdk/robot/framesystem"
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

func TestIceHoldValidation(t *testing.T) {
	if err := validateIceHold(&Config{IceDwellSec: 5}, ""); err != nil {
		t.Errorf("5 s refused: %v", err)
	}
	if err := validateIceHold(&Config{IceDwellSec: maxIceDwellSec + 1}, ""); err == nil {
		t.Error("a dwell over the cap was accepted")
	}
	for px, ok := range map[int]bool{0: true, 450: true, icelevel.MinStopPx - 1: false, icelevel.MaxStopPx + 1: false} {
		if err := validateIceHold(&Config{IceStopPx: px}, ""); (err == nil) != ok {
			t.Errorf("ice_stop_px %d: err = %v, want accepted = %v", px, err, ok)
		}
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

func TestIceActionsRegisteredOnEveryMachine(t *testing.T) {
	iced := (&beanjaminCoffee{cfg: &Config{CanServeIced: true}, settledScene: &sceneState{}}).actionFuncs()
	plain := (&beanjaminCoffee{cfg: &Config{}, settledScene: &sceneState{}}).actionFuncs()
	for _, name := range []string{"ice_place_glass", "ice_pull_flap", "ice_regrab_glass", "dispense_ice"} {
		if _, ok := iced[name]; !ok {
			t.Errorf("%s is not registered on an iced machine", name)
		}
		if _, ok := plain[name]; !ok {
			t.Errorf("%s is not registered with can_serve_iced off", name)
		}
	}
	for _, gone := range []string{"pulse_ice_pin", "move_to_ice_dispense", "check_ice_level"} {
		if _, ok := iced[gone]; ok {
			t.Errorf("%s is still registered", gone)
		}
	}
}

func TestIceActionPreconditions(t *testing.T) {
	cfg := &Config{CanServeIced: true}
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
	s.cfg = &Config{ArmName: "arm", FakeMode: true, CanServeIced: true}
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

// claimsSwitchDownFrom makes the claws switch fail every get_pose_by_name from
// its n-th call on (never, for n 0) and counts the lookups made after the arm
// first moved.
func clawsSwitchDownFrom(s *beanjaminCoffee, f *fakeArm, n int) (lateLookups func() int) {
	sw := s.clawsSw.(*inject.Switch)
	lookup := sw.DoFunc
	var mu sync.Mutex
	calls, late := 0, 0
	sw.DoFunc = func(ctx context.Context, cmd map[string]any) (map[string]any, error) {
		f.mu.Lock()
		moved := len(f.moves) > 0
		f.mu.Unlock()
		mu.Lock()
		calls++
		failing := n > 0 && calls >= n
		if moved {
			late++
		}
		mu.Unlock()
		if failing {
			return nil, errors.New("claws switch unavailable")
		}
		return lookup(ctx, cmd)
	}
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return late
	}
}

const iceDwellLog = "holding the ice flap open"

// The review's case: the claws switch answering the first lookups and then
// failing (e.g. on the second ice_lever_engage, after the dwell) must never
// run part of the flap sequence and leave the flap held open.
func TestIcePoseLookupFailureMovesNothing(t *testing.T) {
	for n := 1; n <= 5; n++ {
		s, f := iceTestCoffee(t)
		logger, logs := logging.NewObservedTestLogger(t)
		s.logger = logger
		clawsSwitchDownFrom(s, f, n)
		end := s.startRun(context.Background(), context.Background(), "ice_pull_flap", false)
		err := s.icePullFlap(withIceDwell(context.Background(), 10*time.Millisecond), context.Background())
		_ = end()
		if err == nil {
			// The switch went down after the action's last lookup.
			if len(f.moves) != 5 {
				t.Errorf("switch down from lookup %d: the action succeeded after %d moves, want 5", n, len(f.moves))
			}
			continue
		}
		if len(f.moves) != 0 {
			t.Errorf("switch down from lookup %d: ran %d arm moves before failing (%v), want none", n, len(f.moves), err)
		}
		if got := logs.FilterMessageSnippet(iceDwellLog).Len(); got != 0 {
			t.Errorf("switch down from lookup %d: the dwell ran", n)
		}
		if s.settledScene.iceFlapOpen {
			t.Errorf("switch down from lookup %d: the flap is recorded held open", n)
		}
	}
}

func TestIcePosesAreAllResolvedBeforeTheArmMoves(t *testing.T) {
	s, f := iceTestCoffee(t)
	late := clawsSwitchDownFrom(s, f, 0)
	end := s.startRun(context.Background(), context.Background(), "ice_pull_flap", false)
	if err := s.icePullFlap(withIceDwell(context.Background(), 10*time.Millisecond), context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
	if got := late(); got != 0 {
		t.Errorf("%d pose lookup(s) happened after the arm started moving, want none", got)
	}
}

// In an order, the ice actions run inside brewAndPrep's "load cup and brew"
// chunk, where their own inChunk calls join it: nothing runs until the outer
// chunk closes and is planned whole.
func TestPullFlapInsideAnOrderChunk(t *testing.T) {
	s, f := iceTestCoffee(t)
	logger, logs := logging.NewObservedTestLogger(t)
	s.logger = logger
	end := s.startRun(context.Background(), context.Background(), "order", false)
	if err := s.inChunk("load cup and brew", func() error {
		if err := s.icePullFlap(withIceDwell(context.Background(), 10*time.Millisecond), context.Background()); err != nil {
			return err
		}
		if len(f.moves) != 0 {
			t.Errorf("ran %d moves before the outer chunk closed, want none", len(f.moves))
		}
		if logs.FilterMessageSnippet(iceDwellLog).Len() != 0 {
			t.Error("the dwell was logged before it ran")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
	if len(f.moves) != 5 {
		t.Errorf("ran %d moves, want 5 (entry, engage, pull, release, rise)", len(f.moves))
	}
	if logs.FilterMessageSnippet(iceDwellLog).Len() != 1 {
		t.Error("the dwell did not log once as it ran")
	}
}

// brewAndPrep settles (runs what its chunk recorded) when the prep fails; a
// pose lookup failing partway must still leave nothing of the flap to run.
func TestFailedPullInsideAnOrderChunkRunsNothingOnSettle(t *testing.T) {
	s, f := iceTestCoffee(t)
	clawsSwitchDownFrom(s, f, 3)
	end := s.startRun(context.Background(), context.Background(), "order", false)
	err := s.inChunk("load cup and brew", func() error {
		if err := s.icePullFlap(withIceDwell(context.Background(), 10*time.Millisecond), context.Background()); err == nil {
			t.Error("the pull succeeded with the switch down")
		}
		return s.settle()
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = end()
	if len(f.moves) != 0 || s.settledScene.iceFlapOpen {
		t.Errorf("ran %d moves, flap open = %v; want nothing run", len(f.moves), s.settledScene.iceFlapOpen)
	}
}

func TestIceFlapLeftOpenRefusesArmMotionUntilProceed(t *testing.T) {
	s, f := iceTestCoffee(t)
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	var gripperCalls atomic.Int32
	g := inject.NewGripper("gripper")
	g.OpenFunc = func(context.Context, map[string]any) error { gripperCalls.Add(1); return nil }
	g.GrabFunc = func(context.Context, map[string]any) (bool, error) { gripperCalls.Add(1); return false, nil }
	s.gripper = g
	fsSvc := inject.NewFrameSystemService("fs")
	fsSvc.FrameSystemConfigFunc = func(context.Context) (*framesystem.Config, error) { return &framesystem.Config{}, nil }
	s.fsSvc = fsSvc

	done := make(chan error, 1)
	go func() {
		_, err := s.executeAction(context.Background(), "ice_pull_flap", actionOptions{iceDwell: 5 * time.Second})
		done <- err
	}()
	for {
		f.mu.Lock()
		n := len(f.moves)
		f.mu.Unlock()
		if n == 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	s.signalCancel()
	if err := <-done; err == nil {
		t.Fatal("a cancelled dwell reported success")
	}
	if !s.settledScene.iceFlapOpen {
		t.Fatal("the flap is not recorded open after a cancel mid-dwell")
	}

	moves, grips := len(f.moves), gripperCalls.Load()
	for name, run := range map[string]func() error{
		"ice_pull_flap": func() error {
			_, err := s.executeAction(context.Background(), "ice_pull_flap", actionOptions{})
			return err
		},
		"plan_only": func() error {
			_, err := s.executeAction(context.Background(), "ice_pull_flap", actionOptions{planOnly: true})
			return err
		},
		"open_gripper": func() error {
			_, err := s.handleOpenGripper(context.Background())
			return err
		},
		// cancel pauses the queue; a fault in a manual action does not.
		"queue, unpaused": func() error {
			s.lease.paused = false
			defer s.lease.pause()
			_, err := s.claimArm("order queue", true)
			return err
		},
	} {
		if err := run(); !errors.Is(err, errIceFlapHeld) {
			t.Errorf("%s with the flap held: err = %v, want the ice flap refusal", name, err)
		}
		if s.lease.busy() {
			t.Errorf("%s: the refusal kept the arm claimed", name)
		}
	}
	if len(f.moves) != moves || gripperCalls.Load() != grips {
		t.Errorf("refused commands moved the arm (%d -> %d) or gripper (%d -> %d)", moves, len(f.moves), grips, gripperCalls.Load())
	}

	if _, err := s.proceedQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.handleOpenGripper(context.Background()); err != nil {
		t.Errorf("open_gripper after proceed: %v", err)
	}
	if gripperCalls.Load() != grips+1 {
		t.Error("open_gripper after proceed did not open the gripper")
	}
}

// watchIce makes the hold watch a camera that serves the icelevel fixtures in
// frames in turn, repeating the last; "" is a failed read.
func watchIce(t *testing.T, s *beanjaminCoffee, frames ...string) {
	t.Helper()
	var images []camera.NamedImage
	for _, name := range frames {
		if name == "" {
			images = append(images, camera.NamedImage{})
			continue
		}
		raw, err := os.ReadFile(filepath.Join("icelevel", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		img, err := camera.NamedImageFromBytes(raw, iceCameraSource, "image/jpeg", data.Annotations{})
		if err != nil {
			t.Fatal(err)
		}
		images = append(images, img)
	}
	calls := 0
	cam := inject.NewCamera("cam")
	cam.ImagesFunc = func(context.Context, []string, map[string]any) ([]camera.NamedImage, resource.ResponseMetadata, error) {
		i := min(calls, len(images)-1)
		calls++
		if frames[i] == "" {
			return nil, resource.ResponseMetadata{}, errors.New("camera down")
		}
		return images[i : i+1], resource.ResponseMetadata{}, nil
	}
	s.iceCamera = cam
	s.cfg.IceStopPx = 440
}

func TestHoldUntilIceLevel(t *testing.T) {
	const fallback = 1200 * time.Millisecond
	for name, tc := range map[string]struct {
		frames   []string
		min, max time.Duration
		warned   bool
	}{
		"stops once the ice is confirmed at the level": {[]string{"empty.jpg", "low.jpg", "mid.jpg", "high.jpg"}, 500 * time.Millisecond, 1100 * time.Millisecond, false},
		"one high reading is not enough":               {[]string{"mid.jpg", "low.jpg"}, 2 * time.Second, 3 * time.Second, true},
		"no ice runs to the cap":                       {[]string{"empty.jpg"}, 2 * time.Second, 3 * time.Second, true},
		"an unreadable level holds the fixed dwell":    {[]string{""}, fallback, 1900 * time.Millisecond, false},
		"a frame from elsewhere holds the fixed dwell": {[]string{"flap_closed.jpg"}, fallback, 1900 * time.Millisecond, false},
		"a passing camera error is ridden out":         {[]string{"", "", "mid.jpg"}, 500 * time.Millisecond, 1100 * time.Millisecond, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := &beanjaminCoffee{cfg: &Config{IceDwellMaxSec: 2}, logger: logging.NewTestLogger(t), queue: order.NewQueue()}
			watchIce(t, s, tc.frames...)
			var said []string
			voice := inject.NewGenericService("speech")
			voice.DoFunc = func(_ context.Context, cmd map[string]any) (map[string]any, error) {
				said = append(said, fmt.Sprint(cmd["say_async"]))
				return nil, nil
			}
			s.speaker = speech.NewSpeaker(voice, false)
			start := time.Now()
			if err := s.holdUntilIceLevel(context.Background(), fallback); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start); took < tc.min || took > tc.max {
				t.Errorf("held for %s, want %s-%s", took, tc.min, tc.max)
			}
			if warned := slices.Equal(said, []string{lightOnIceWarning}); warned != tc.warned || (!warned && len(said) > 0) {
				t.Errorf("said %q, want the light-on-ice warning = %v", said, tc.warned)
			}
		})
	}
}

func TestHoldUntilIceLevelIsCancelled(t *testing.T) {
	s := &beanjaminCoffee{cfg: &Config{}, logger: logging.NewTestLogger(t), queue: order.NewQueue()}
	watchIce(t, s, "empty.jpg")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := s.holdUntilIceLevel(ctx, time.Second); err == nil {
		t.Error("a cancelled hold reported success")
	}
}

func TestPullFlapWatchesTheLevelUnlessGivenADwell(t *testing.T) {
	s, f := iceTestCoffee(t)
	watchIce(t, s, "high.jpg")
	end := s.startRun(context.Background(), context.Background(), "ice_pull_flap", false)
	if err := s.icePullFlap(context.Background(), context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
	if len(f.moves) != 5 || s.settledScene.iceFlapOpen {
		t.Errorf("ran %d moves, flap open = %v; want 5 moves and the flap let go", len(f.moves), s.settledScene.iceFlapOpen)
	}
	if hold := s.iceHold(withIceDwell(context.Background(), time.Second), "test"); hold.sleep != time.Second {
		t.Errorf("a call's own ice_dwell_sec held for %s, want 1s", hold.sleep)
	}
}
