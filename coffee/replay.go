package coffee

// Replay runs a recorded order (recording.go) again on this build's code. The
// cell is made of fakes answering from the recording: an arm that goes wherever
// it is told at once, a gripper whose jaws settle where the recorded ones did,
// pose switches, vision services and a frame system service serving what the
// order read. The order then runs through the real brew cycle, planning every
// motion, with every timed wait skipped. Outputs (speech, Slack, clips, the
// sensors) are left unconfigured.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/golang/geo/r3"
	commonpb "go.viam.com/api/common/v1"
	vispb "go.viam.com/api/service/vision/v1"
	"go.viam.com/rdk/components/arm"
	"go.viam.com/rdk/components/board"
	"go.viam.com/rdk/components/gripper"
	toggleswitch "go.viam.com/rdk/components/switch"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/pointcloud"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/resource"
	"go.viam.com/rdk/robot/framesystem"
	generic "go.viam.com/rdk/services/generic"
	"go.viam.com/rdk/services/vision"
	"go.viam.com/rdk/spatialmath"
	"go.viam.com/rdk/testutils/inject"
	viz "go.viam.com/rdk/vision"
	"go.viam.com/rdk/vision/classification"
	"go.viam.com/rdk/vision/detection3d"
	"google.golang.org/protobuf/encoding/protojson"

	"beanjamin/coffee/clips"
	"beanjamin/coffee/icevision"
	"beanjamin/coffee/order"
	"beanjamin/coffee/report"
	"beanjamin/coffee/speech"
)

// ReplayOptions tunes a Replay.
type ReplayOptions struct {
	// SavePlansDir, when set, is where the replay saves its plan requests and
	// detection snapshots, as save_motion_requests_dir does on a machine.
	SavePlansDir string
	// ConfigPatch is merged over the recorded config's top-level attributes,
	// e.g. to give a field this build needs that the recording predates.
	ConfigPatch map[string]any
	// Logger receives the order's logs; a no-op logger when nil.
	Logger logging.Logger
}

// ReplayResult is how a replayed order went.
type ReplayResult struct {
	OrderID string
	Drink   string
	// Error is empty when the order completed.
	Error      string
	FailedStep string
	Took       time.Duration
	// Motions is every motion the replay planned, in planning order.
	Motions []RecordedMotion
	// Drift lists where the replay's motions part from the recorded ones.
	Drift []MotionDrift
	// Warnings are the places the replay had to make up an input the
	// recording does not hold, or left recorded inputs unread.
	Warnings []string
}

// Passed reports whether the replayed order completed.
func (r *ReplayResult) Passed() bool { return r.Error == "" }

// MotionDrift is one place a replay's motions part from the recording's: a
// motion whose goal moved, or one only one side planned.
type MotionDrift struct {
	Index int
	Label string
	// Frame is the goal frame that moved; "" when the motion itself differs.
	Frame    string
	DistMm   float64
	AngleDeg float64
	Note     string
}

func (d MotionDrift) String() string {
	if d.Frame == "" {
		return fmt.Sprintf("motion %d %q: %s", d.Index+1, d.Label, d.Note)
	}
	return fmt.Sprintf("motion %d %q: goal for %q moved %.1f mm, %.1f°", d.Index+1, d.Label, d.Frame, d.DistMm, d.AngleDeg)
}

// Goal drift under these is noise from the planner and float round trips.
const (
	driftTolMm   = 0.5
	driftTolDegs = 0.5
)

// replayInputs answers what the order reads from the cell's state rather than a
// resource, and collects the warnings the fakes raise.
type replayInputs struct {
	mu       sync.Mutex
	cart     []bool
	warnings []string
}

func (in *replayInputs) warn(format string, args ...any) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.warnings = append(in.warnings, fmt.Sprintf(format, args...))
}

// cartDocked answers the next wait for the delivery cart.
func (in *replayInputs) cartDocked() bool {
	in.mu.Lock()
	if len(in.cart) == 0 {
		in.mu.Unlock()
		in.warn("the order waited for the delivery cart more often than recorded; treated as not docked")
		return false
	}
	docked := in.cart[0]
	in.cart = in.cart[1:]
	in.mu.Unlock()
	return docked
}

// Replay runs rec's order on this build's code and reports how it went. An
// error means the replay could not be set up; a failed order is reported in
// the result.
func Replay(ctx context.Context, rec *OrderRecording, opts ReplayOptions) (*ReplayResult, error) {
	if rec.Start.StrandedScene != "" {
		return nil, fmt.Errorf("the order started with a scene a previous run left (%s), which the recording does not hold", rec.Start.StrandedScene)
	}
	if rec.FrameSystem == nil {
		return nil, errors.New("the recording holds no frame system")
	}
	logger := opts.Logger
	if logger == nil {
		logger = logging.NewBlankLogger("replay")
	}
	conf, err := replayConfig(rec.Config, opts)
	if err != nil {
		return nil, err
	}
	s, err := newReplayCoffee(ctx, rec, conf, logger)
	if err != nil {
		return nil, err
	}
	defer s.Close(context.Background()) //nolint:errcheck

	s.queue.Enqueue(rec.Order)
	cancelCtx, err := s.lease.claimAutomated("replay")
	if err != nil {
		return nil, err
	}
	o, _ := s.queue.Start()
	orderLogger := logger.WithFields("order_id", o.ID)
	s.activeLogger.Store(&orderLogger)
	s.startOrderRecording(ctx, o)

	began := time.Now()
	execErr := s.replayOrder(ctx, cancelCtx, o)
	res := &ReplayResult{OrderID: o.ID, Drink: o.Drink, Took: time.Since(began)}
	if execErr != nil {
		res.Error = execErr.Error()
		res.FailedStep, _ = s.currentStep.Load().(string)
	}
	if replayed := s.recorder.take(); replayed != nil {
		res.Motions = replayed.Motions
	}
	res.Drift = motionDrift(rec.Motions, res.Motions)
	res.Warnings = append(res.Warnings, s.replay.warnings...)
	s.lease.release()
	return res, nil
}

// replayOrder runs the order as the queue does, turning a panic into the
// order's error.
func (s *beanjaminCoffee) replayOrder(ctx, cancelCtx context.Context, o order.Order) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	return s.executeQueuedOrder(ctx, cancelCtx, o)
}

// replayConfig is the recorded config with the patch merged over it, minus
// what only makes sense on the machine.
func replayConfig(raw json.RawMessage, opts ReplayOptions) (*Config, error) {
	attrs := map[string]any{}
	if err := json.Unmarshal(raw, &attrs); err != nil {
		return nil, fmt.Errorf("recorded config: %w", err)
	}
	for k, v := range opts.ConfigPatch {
		attrs[k] = v
	}
	data, err := json.Marshal(attrs)
	if err != nil {
		return nil, err
	}
	var conf Config
	if err := json.Unmarshal(data, &conf); err != nil {
		return nil, fmt.Errorf("recorded config: %w", err)
	}
	conf.SaveMotionRequestsDir = opts.SavePlansDir
	conf.DataDir = ""
	conf.KeepAlive = nil
	// The ice dwell watches the glass fill through the camera in real time,
	// which a recording can't reproduce; the timed dispense stands in for it.
	conf.IceVisionEnabled = false
	return &conf, nil
}

// newReplayCoffee builds the service as NewCoffee does, from fakes answering
// from rec.
func newReplayCoffee(ctx context.Context, rec *OrderRecording, conf *Config, logger logging.Logger) (*beanjaminCoffee, error) {
	in := &replayInputs{cart: slices.Clone(rec.CartDocked)}

	parts, err := frameSystemPartsFromJSON(rec.FrameSystem)
	if err != nil {
		return nil, err
	}
	fsSvc := inject.NewFrameSystemService("replay")
	fsSvc.FrameSystemConfigFunc = func(context.Context) (*framesystem.Config, error) {
		return &framesystem.Config{Parts: parts}, nil
	}
	frameSystem, err := framesystem.NewFromService(ctx, fsSvc, nil)
	if err != nil {
		return nil, fmt.Errorf("build frame system: %w", err)
	}
	if err := applyJointLimits(logger, frameSystem, conf.InputRangeOverride); err != nil {
		return nil, fmt.Errorf("apply joint limits: %w", err)
	}
	if frameSystem.Frame(conf.SrcCameraName) == nil {
		return nil, fmt.Errorf("src_camera_name %q not found in the recorded frame system", conf.SrcCameraName)
	}
	if err := checkGrinderShields(frameSystem, conf.beanNames()); err != nil {
		return nil, err
	}

	switchNamed := func(name string) toggleswitch.Switch {
		if name == "" {
			return nil
		}
		return replaySwitch(name, rec.Switches[name])
	}
	visionNamed := func(enabled bool, name string) vision.Service {
		if !enabled || name == "" {
			return nil
		}
		return replayVision(name, rec.Vision[name], in)
	}

	cancelCtx, cancelFunc := context.WithCancel(context.Background())
	speaker := speech.NewSpeaker(nil, conf.Conversational)
	s := &beanjaminCoffee{
		name:               resource.NewName(generic.API, "replay"),
		logger:             logger,
		cfg:                conf,
		filterSw:           switchNamed(conf.PoseSwitcherName),
		clawsSw:            switchNamed(conf.ClawsPoseSwitcherName),
		cameraObserveSw:    switchNamed(conf.CameraObservePoseSwitcherName),
		arm:                replayArm(conf.ArmName, rec.Start.ArmInputs),
		fsSvc:              fsSvc,
		settledScene:       &sceneState{fs: frameSystem, doorOpenDegs: rec.Start.DoorOpenDegs, hotWaterOpenDegs: rec.Start.HotWaterOpenDegs},
		speaker:            speaker,
		faultAlarm:         speech.NewFaultAlarm(speaker, logger),
		iceBoard:           replayBoard(conf.IceDispenseBoardName),
		slackNotifier:      report.NewNotifier(nil),
		delivery:           newDeliveryCart(),
		servingSlot:        &servingSlotStore{label: servingAreaFrameName, next: rec.Start.ServingSlot},
		dirtyContainerSlot: &servingSlotStore{label: dirtyContainerAreaFrameName, next: rec.Start.DirtyContainerSlot},
		clips:              clips.NewSaver(nil, "", logger),
		gripper:            replayGripper(conf.GripperName, rec.Gripper, in),
		lease:              armLease{cancelCtx: cancelCtx, cancelFunc: cancelFunc},
		queue:              order.NewQueue(),
		drinkDurations:     &drinkDurationStore{},
		queueStop:          make(chan struct{}),
		cupVision:          visionNamed(true, conf.CupVisionServiceName),
		cupCameraName:      conf.SrcCameraName,
		iceVision:          icevision.NewDetector(nil, iceVisionParams(conf)),
		glassVision:        visionNamed(conf.CanServeIced, conf.GlassVisionServiceName),
		mugVision:          visionNamed(conf.CanServeMugDrinks, conf.MugVisionServiceName),

		deliverySlotsVision: visionNamed(true, conf.DeliverySlotsVisionServiceName),
		recorder:            &orderRecorder{},
		replay:              in,
		skipWaits:           true,
	}
	if conf.CanServeIced {
		s.glassObserveSw = switchNamed(conf.GlassObservePoseSwitcherName)
	}
	if conf.CanServeMugDrinks {
		s.mugObserveSw = switchNamed(conf.MugObservePoseSwitcherName)
	}
	if conf.DeliverySlotsVisionServiceName != "" {
		s.deliveryCartObserveSw = switchNamed(conf.DeliveryCartObservePoseSwitcherName)
	}
	if err := s.validateConfiguredPoses(ctx); err != nil {
		cancelFunc()
		return nil, err
	}
	return s, nil
}

// take ends the recording in progress and returns it.
func (r *orderRecorder) take() *OrderRecording {
	r.switchSnapshot.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := r.rec
	r.rec = nil
	return rec
}

// replayArm goes wherever it is told at once, starting at start.
func replayArm(name string, start []float64) arm.Arm {
	var mu sync.Mutex
	at := slices.Clone(start)
	a := inject.NewArm(name)
	a.CurrentInputsFunc = func(context.Context) ([]referenceframe.Input, error) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(at), nil
	}
	a.MoveThroughJointPositionsFunc = func(_ context.Context, positions [][]referenceframe.Input, _ *arm.MoveOptions, _ map[string]any) error {
		if len(positions) == 0 {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		at = slices.Clone(positions[len(positions)-1])
		return nil
	}
	a.StopFunc = func(context.Context, map[string]any) error { return nil }
	a.IsMovingFunc = func(context.Context) (bool, error) { return false, nil }
	return a
}

// replayGripper settles its jaws, after each Open and each Grab in turn, where
// the recorded ones did. Past the recording it repeats the last recorded
// position of that kind, and warns.
func replayGripper(name string, rec RecordedGripper, in *replayInputs) gripper.Gripper {
	var mu sync.Mutex
	pos := 0.0
	if rec.StartPos != nil {
		pos = *rec.StartPos
	}
	opens, grabs := 0, 0
	settle := func(kind string, tape []*float64, n *int) {
		mu.Lock()
		defer mu.Unlock()
		i := *n
		*n++
		if i < len(tape) && tape[i] != nil {
			pos = *tape[i]
			return
		}
		for j := min(i, len(tape)) - 1; j >= 0; j-- {
			if tape[j] != nil {
				in.warn("gripper %s #%d is not in the recording; its jaws settle where %s #%d did (pos %.0f)", kind, i+1, kind, j+1, *tape[j])
				pos = *tape[j]
				return
			}
		}
		in.warn("gripper %s #%d is not in the recording and none was read; the jaws stay at pos %.0f", kind, i+1, pos)
	}
	g := inject.NewGripper(name)
	g.OpenFunc = func(context.Context, map[string]any) error {
		settle("open", rec.OpenPos, &opens)
		return nil
	}
	g.GrabFunc = func(context.Context, map[string]any) (bool, error) {
		settle("grab", rec.GrabPos, &grabs)
		return true, nil
	}
	g.DoFunc = func(_ context.Context, cmd map[string]any) (map[string]any, error) {
		if _, ok := cmd["get"]; !ok {
			return nil, fmt.Errorf("replay gripper: unsupported command %v", cmd)
		}
		mu.Lock()
		defer mu.Unlock()
		return map[string]any{"pos": pos}, nil
	}
	return g
}

// replaySwitch serves the recorded poses of the switch named name.
func replaySwitch(name string, rec *RecordedSwitch) toggleswitch.Switch {
	sw := inject.NewSwitch(name)
	sw.GetNumberOfPositionsFunc = func(context.Context, map[string]any) (uint32, []string, error) {
		if rec == nil {
			return 0, nil, fmt.Errorf("switch %q is not in the recording", name)
		}
		return uint32(len(rec.Positions)), rec.Positions, nil //nolint:gosec
	}
	sw.DoFunc = func(_ context.Context, cmd map[string]any) (map[string]any, error) {
		pose, ok := cmd["get_pose_by_name"].(string)
		if !ok {
			return nil, fmt.Errorf("replay switch %q: unsupported command %v", name, cmd)
		}
		if rec == nil {
			return nil, fmt.Errorf("switch %q is not in the recording", name)
		}
		resp, ok := rec.Poses[pose]
		if !ok {
			return nil, fmt.Errorf("unknown pose name %q (not in the recording of switch %q)", pose, name)
		}
		return resp, nil
	}
	return sw
}

// replayVision answers each call with the next recorded answer of the service
// named name. Past the recording it fails the call.
func replayVision(name string, tape []RecordedVisionCall, in *replayInputs) vision.Service {
	var mu sync.Mutex
	next := func(method string) (RecordedVisionCall, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(tape) == 0 {
			in.warn("vision service %q was called more often than recorded (%s)", name, method)
			return RecordedVisionCall{}, fmt.Errorf("replay: no recorded %s answer left for vision service %q", method, name)
		}
		call := tape[0]
		tape = tape[1:]
		if call.Method != method {
			return call, fmt.Errorf("replay: vision service %q was asked for %s where the recording has %s", name, method, call.Method)
		}
		if call.Error != "" {
			return call, errors.New(call.Error)
		}
		return call, nil
	}
	v := inject.NewVisionService(name)
	v.GetObjectPointCloudsFunc = func(context.Context, string, map[string]any) ([]*viz.Object, error) {
		call, err := next(visionMethodObjects)
		if err != nil {
			return nil, err
		}
		return replayObjects(call.Objects)
	}
	v.GetDetections3DFunc = func(context.Context, string, map[string]any) ([]*detection3d.Detection, error) {
		call, err := next(visionMethodDetections3D)
		if err != nil {
			return nil, err
		}
		return replayDetections(call.Detections)
	}
	return v
}

func replayObjects(recorded []RecordedObject) ([]*viz.Object, error) {
	out := make([]*viz.Object, 0, len(recorded))
	for i, o := range recorded {
		var geom *commonpb.Geometry
		if o.Geometry != nil {
			geom = &commonpb.Geometry{}
			if err := protojson.Unmarshal(o.Geometry, geom); err != nil {
				return nil, fmt.Errorf("recorded object %d geometry: %w", i, err)
			}
		}
		var pc pointcloud.PointCloud
		if o.PCD != nil {
			var err error
			if pc, err = pointcloud.ReadPCD(bytes.NewReader(o.PCD), ""); err != nil {
				return nil, fmt.Errorf("recorded object %d points: %w", i, err)
			}
		}
		obj, err := viz.NewObjectWithLabel(pc, geom.GetLabel(), geom)
		if err != nil {
			return nil, fmt.Errorf("recorded object %d: %w", i, err)
		}
		out = append(out, obj)
	}
	return out, nil
}

func replayDetections(recorded []json.RawMessage) ([]*detection3d.Detection, error) {
	out := make([]*detection3d.Detection, 0, len(recorded))
	for i, data := range recorded {
		var p vispb.Detection3D
		if err := protojson.Unmarshal(data, &p); err != nil {
			return nil, fmt.Errorf("recorded detection %d: %w", i, err)
		}
		transforms, err := referenceframe.LinkInFramesFromTransformsProtobuf(p.Transforms)
		if err != nil {
			return nil, fmt.Errorf("recorded detection %d: %w", i, err)
		}
		det := &detection3d.Detection{Transforms: transforms}
		for _, c := range p.Classifications {
			det.Classifications = append(det.Classifications, classification.NewClassification(c.Confidence, c.ClassName))
		}
		if p.Metadata != nil {
			det.Metadata = p.Metadata.AsMap()
		}
		out = append(out, det)
	}
	return out, nil
}

// replayBoard is an ice board whose pin reads and writes always succeed; nil
// when no board is configured.
func replayBoard(name string) board.Board {
	if name == "" {
		return nil
	}
	pin := &inject.GPIOPin{
		SetFunc: func(context.Context, bool, map[string]any) error { return nil },
		GetFunc: func(context.Context, map[string]any) (bool, error) { return false, nil },
	}
	b := inject.NewBoard(name)
	b.GPIOPinByNameFunc = func(string) (board.GPIOPin, error) { return pin, nil }
	return b
}

// motionDrift compares the replay's motions with the recording's, pairing them
// in planning order.
func motionDrift(recorded, replayed []RecordedMotion) []MotionDrift {
	var drift []MotionDrift
	for i := range max(len(recorded), len(replayed)) {
		switch {
		case i >= len(recorded):
			drift = append(drift, MotionDrift{Index: i, Label: replayed[i].Label, Note: "planned only in the replay"})
			continue
		case i >= len(replayed):
			drift = append(drift, MotionDrift{Index: i, Label: recorded[i].Label, Note: "planned only in the recording"})
			continue
		}
		was, now := recorded[i], replayed[i]
		if was.Label != now.Label {
			drift = append(drift, MotionDrift{Index: i, Label: now.Label, Note: fmt.Sprintf("the recording planned %q here", was.Label)})
			continue
		}
		for frame, wasGoal := range was.Goals {
			nowGoal, ok := now.Goals[frame]
			if !ok {
				drift = append(drift, MotionDrift{Index: i, Label: now.Label, Note: fmt.Sprintf("no goal for %q in the replay", frame)})
				continue
			}
			if wasGoal.Parent != nowGoal.Parent {
				drift = append(drift, MotionDrift{Index: i, Label: now.Label, Note: fmt.Sprintf(
					"goal for %q is in %q, was in %q", frame, nowGoal.Parent, wasGoal.Parent)})
				continue
			}
			dist, angle := poseDistance(wasGoal, nowGoal)
			if dist > driftTolMm || angle > driftTolDegs {
				drift = append(drift, MotionDrift{Index: i, Label: now.Label, Frame: frame, DistMm: dist, AngleDeg: angle})
			}
		}
	}
	return drift
}

// poseDistance is how far apart a and b are, in millimeters and degrees.
func poseDistance(a, b RecordedPose) (mm, degs float64) {
	pa, pb := a.pose(), b.pose()
	mm = pa.Point().Distance(pb.Point())
	diff := spatialmath.PoseBetween(pa, pb).Orientation().AxisAngles()
	return mm, math.Abs(diff.Theta) * 180 / math.Pi
}

func (p RecordedPose) pose() spatialmath.Pose {
	return spatialmath.NewPose(
		r3.Vector{X: p.X, Y: p.Y, Z: p.Z},
		&spatialmath.OrientationVectorDegrees{OX: p.OX, OY: p.OY, OZ: p.OZ, Theta: p.Theta},
	)
}
