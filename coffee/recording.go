package coffee

// Order recordings: everything an order read from the cell that can't be worked
// out offline, saved so Replay (replay.go) can run the order again on newer
// code. The service records an order whenever save_motion_requests_dir is set,
// by wrapping the dependencies it reads from (the pose switches, the vision
// services, the gripper and the frame system service).

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	pb "go.viam.com/api/robot/v1"
	vispb "go.viam.com/api/service/vision/v1"
	"go.viam.com/rdk/components/gripper"
	toggleswitch "go.viam.com/rdk/components/switch"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/motionplan/armplanning"
	"go.viam.com/rdk/pointcloud"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/robot/framesystem"
	"go.viam.com/rdk/services/vision"
	viz "go.viam.com/rdk/vision"
	"go.viam.com/rdk/vision/detection3d"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"

	"beanjamin/coffee/order"
)

// recordingFormatVersion is bumped whenever OrderRecording changes in a way an
// older Replay can't read.
const recordingFormatVersion = 1

// recordingFileSuffix ends every recording's file name. The data manager tags
// the file with the order ID from its tag= directory, so fetch-order downloads
// it along with the order's plan requests.
const recordingFileSuffix = "_order_recording.json"

// OrderRecording is one order as the cell answered it: the order, the service's
// config, where the cell stood when it started, and every reading the order
// took from it, in the order each source was read.
type OrderRecording struct {
	FormatVersion int       `json:"format_version"`
	RecordedAt    time.Time `json:"recorded_at"`
	// Revision is the VCS revision the recording module was built from, when
	// the build carries one.
	Revision string          `json:"revision,omitempty"`
	Order    order.Order     `json:"order"`
	Config   json.RawMessage `json:"config"`
	Start    RecordedStart   `json:"start"`
	// FrameSystem is the frame system service's config as the order read it,
	// one protojson robot.v1.FrameSystemConfig per part.
	FrameSystem []json.RawMessage `json:"frame_system"`
	// Switches holds every pose switch's positions and poses, keyed by switch
	// name.
	Switches map[string]*RecordedSwitch `json:"switches"`
	// Vision holds each vision service's answers in call order, keyed by
	// service name.
	Vision  map[string][]RecordedVisionCall `json:"vision"`
	Gripper RecordedGripper                 `json:"gripper"`
	// CartDocked is whether the delivery cart was docked for the order, once
	// per time the order waited for it.
	CartDocked []bool `json:"cart_docked,omitempty"`
	// Motions is every motion the order planned, in planning order.
	Motions []RecordedMotion `json:"motions"`
	Outcome RecordedOutcome  `json:"outcome"`
}

// RecordedStart is where the cell stood when the order started.
type RecordedStart struct {
	ArmInputs        []float64 `json:"arm_inputs"`
	DoorOpenDegs     float64   `json:"door_open_degs,omitempty"`
	HotWaterOpenDegs float64   `json:"hot_water_open_degs,omitempty"`
	// ServingSlot and DirtyContainerSlot are the placement areas' round-robin
	// counters.
	ServingSlot        uint64 `json:"serving_slot"`
	DirtyContainerSlot uint64 `json:"dirty_container_slot"`
	// ChocolateLever is the side the chocolate dispenser's lever stood on, as
	// persisted.
	ChocolateLever uint64 `json:"chocolate_lever"`
	// NextMugHook is the rack hook the next mug pickup tries first.
	NextMugHook uint64 `json:"next_mug_hook"`
	// StrandedScene names what a previous run left in the scene (a held item,
	// a locked filter, a staged glass). Such an order kept that scene instead
	// of reading the frame system, so it can't be replayed.
	StrandedScene string `json:"stranded_scene,omitempty"`
}

// RecordedSwitch is a pose switch's positions and the get_pose_by_name answer
// for each pose.
type RecordedSwitch struct {
	Positions []string                  `json:"positions"`
	Poses     map[string]map[string]any `json:"poses"`
}

// RecordedVisionCall is one vision service answer: the objects of a
// GetObjectPointClouds or the detections of a GetDetections3D.
type RecordedVisionCall struct {
	Method  string           `json:"method"`
	Error   string           `json:"error,omitempty"`
	Objects []RecordedObject `json:"objects,omitempty"`
	// Detections are protojson service.vision.v1.Detection3D messages.
	Detections []json.RawMessage `json:"detections,omitempty"`
}

// RecordedObject is one detected object: its points as a binary PCD and its
// geometry as a protojson common.v1.Geometry.
type RecordedObject struct {
	PCD      []byte          `json:"pcd"`
	Geometry json.RawMessage `json:"geometry,omitempty"`
}

const (
	visionMethodObjects      = "GetObjectPointClouds"
	visionMethodDetections3D = "GetDetections3D"
)

// RecordedGripper is where the jaws settled. StartPos is the first reading,
// before the order moved them; OpenPos and GrabPos hold, for each Open and
// each Grab in turn, the last reading before the next command (nil when the
// order did not read the jaws in between).
type RecordedGripper struct {
	StartPos *float64   `json:"start_pos,omitempty"`
	OpenPos  []*float64 `json:"open_pos"`
	GrabPos  []*float64 `json:"grab_pos"`
}

// RecordedMotion is one planned motion: its label, the step it was planned
// in, its goal for each frame, and the planning error if it failed.
type RecordedMotion struct {
	Label string                  `json:"label"`
	Step  string                  `json:"step,omitempty"`
	Goals map[string]RecordedPose `json:"goals"`
	Error string                  `json:"error,omitempty"`
}

// RecordedPose is a pose in its parent frame, in millimeters and an
// orientation vector in degrees.
type RecordedPose struct {
	Parent string  `json:"parent"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Z      float64 `json:"z"`
	OX     float64 `json:"o_x"`
	OY     float64 `json:"o_y"`
	OZ     float64 `json:"o_z"`
	Theta  float64 `json:"theta"`
}

// RecordedOutcome is how the order ended: Error is empty on success.
type RecordedOutcome struct {
	Error       string  `json:"error,omitempty"`
	FailedStep  string  `json:"failed_step,omitempty"`
	DurationSec float64 `json:"duration_sec"`
}

// ReadOrderRecording reads a recording saved as JSON, gzipped when the name
// ends in .gz.
func ReadOrderRecording(path string) (*OrderRecording, error) {
	f, err := os.Open(path) //nolint:gosec // the path is the caller's to choose
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		defer gz.Close() //nolint:errcheck
		r = gz
	}
	var rec OrderRecording
	if err := json.NewDecoder(r).Decode(&rec); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if rec.FormatVersion != recordingFormatVersion {
		return nil, fmt.Errorf("%s: recording format %d, this build reads %d", path, rec.FormatVersion, recordingFormatVersion)
	}
	return &rec, nil
}

// Write saves the recording as JSON, gzipped when path ends in .gz.
func (rec *OrderRecording) Write(path string) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if strings.HasSuffix(path, ".gz") {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		if _, err := gz.Write(data); err != nil {
			return err
		}
		if err := gz.Close(); err != nil {
			return err
		}
		data = buf.Bytes()
	}
	return os.WriteFile(path, data, 0o600)
}

// Scrub removes what identifies the customer, for a recording that is going to
// be shared, e.g. committed as a replay test.
func (rec *OrderRecording) Scrub() {
	o := &rec.Order
	o.CustomerName = "Replay"
	o.ModifiedCustomerName = ""
	o.CustomerEmail = ""
	o.Greeting = ""
	o.Completion = ""
}

// orderRecorder collects the recording of the order in progress. Its methods
// are safe on a nil recorder, which records nothing, and outside an order.
type orderRecorder struct {
	mu  sync.Mutex
	rec *OrderRecording
	// switchSnapshot finishes reading every pose switch, which runs alongside
	// the order since it takes a round trip per pose.
	switchSnapshot sync.WaitGroup
	// gripperCmd is the gripper command the last reading belongs to.
	gripperCmd gripperCommand
}

type gripperCommand int

const (
	gripperCmdNone gripperCommand = iota
	gripperCmdOpen
	gripperCmdGrab
)

// recording runs fn on the order's recording, if one is in progress.
func (r *orderRecorder) recording(fn func(rec *OrderRecording)) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rec != nil {
		fn(r.rec)
	}
}

func (r *orderRecorder) noteVision(name string, call RecordedVisionCall) {
	r.recording(func(rec *OrderRecording) {
		rec.Vision[name] = append(rec.Vision[name], call)
	})
}

func (r *orderRecorder) noteSwitchPose(name, pose string, resp map[string]any) {
	r.recording(func(rec *OrderRecording) {
		sw := rec.Switches[name]
		if sw == nil {
			sw = &RecordedSwitch{Poses: map[string]map[string]any{}}
			rec.Switches[name] = sw
		}
		sw.Poses[pose] = resp
	})
}

func (r *orderRecorder) noteSwitchPositions(name string, positions []string) {
	r.recording(func(rec *OrderRecording) {
		sw := rec.Switches[name]
		if sw == nil {
			sw = &RecordedSwitch{Poses: map[string]map[string]any{}}
			rec.Switches[name] = sw
		}
		sw.Positions = positions
	})
}

func (r *orderRecorder) noteGripperCommand(cmd gripperCommand) {
	r.recording(func(rec *OrderRecording) {
		r.gripperCmd = cmd
		switch cmd {
		case gripperCmdOpen:
			rec.Gripper.OpenPos = append(rec.Gripper.OpenPos, nil)
		case gripperCmdGrab:
			rec.Gripper.GrabPos = append(rec.Gripper.GrabPos, nil)
		case gripperCmdNone:
		}
	})
}

func (r *orderRecorder) noteGripperPos(pos float64) {
	r.recording(func(rec *OrderRecording) {
		switch r.gripperCmd {
		case gripperCmdNone:
			if rec.Gripper.StartPos == nil {
				rec.Gripper.StartPos = &pos
			}
		case gripperCmdOpen:
			rec.Gripper.OpenPos[len(rec.Gripper.OpenPos)-1] = &pos
		case gripperCmdGrab:
			rec.Gripper.GrabPos[len(rec.Gripper.GrabPos)-1] = &pos
		}
	})
}

func (r *orderRecorder) noteCartDocked(docked bool) {
	r.recording(func(rec *OrderRecording) {
		rec.CartDocked = append(rec.CartDocked, docked)
	})
}

// noteFrameSystem keeps the first frame system config the order reads, the one
// it refreshes its scene from.
func (r *orderRecorder) noteFrameSystem(cfg *framesystem.Config) error {
	var err error
	r.recording(func(rec *OrderRecording) {
		if rec.FrameSystem != nil {
			return
		}
		var parts []json.RawMessage
		if parts, err = frameSystemPartsJSON(cfg.Parts); err == nil {
			rec.FrameSystem = parts
		}
	})
	return err
}

// noteMotion records a planned motion's goals.
func (r *orderRecorder) noteMotion(req *armplanning.PlanRequest, label, step string, planErr error) {
	r.recording(func(rec *OrderRecording) {
		rec.Motions = append(rec.Motions, recordedMotion(req, label, step, planErr))
	})
}

func recordedMotion(req *armplanning.PlanRequest, label, step string, planErr error) RecordedMotion {
	m := RecordedMotion{Label: label, Step: step, Goals: map[string]RecordedPose{}}
	if planErr != nil {
		m.Error = planErr.Error()
	}
	if req == nil || len(req.Goals) == 0 {
		return m
	}
	for frame, goal := range req.Goals[len(req.Goals)-1].Poses() {
		pt := goal.Pose().Point()
		ov := goal.Pose().Orientation().OrientationVectorDegrees()
		m.Goals[frame] = RecordedPose{
			Parent: goal.Parent(), X: pt.X, Y: pt.Y, Z: pt.Z,
			OX: ov.OX, OY: ov.OY, OZ: ov.OZ, Theta: ov.Theta,
		}
	}
	return m
}

func frameSystemPartsJSON(parts []*referenceframe.FrameSystemPart) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, 0, len(parts))
	for _, part := range parts {
		p, err := part.ToProtobuf()
		if err != nil {
			return nil, fmt.Errorf("frame system part %q: %w", part.FrameConfig.Name(), err)
		}
		data, err := protojson.Marshal(p)
		if err != nil {
			return nil, err
		}
		out = append(out, data)
	}
	return out, nil
}

func frameSystemPartsFromJSON(parts []json.RawMessage) ([]*referenceframe.FrameSystemPart, error) {
	out := make([]*referenceframe.FrameSystemPart, 0, len(parts))
	for i, data := range parts {
		var p pb.FrameSystemConfig
		if err := protojson.Unmarshal(data, &p); err != nil {
			return nil, fmt.Errorf("frame system part %d: %w", i, err)
		}
		part, err := referenceframe.ProtobufToFrameSystemPart(&p)
		if err != nil {
			return nil, fmt.Errorf("frame system part %d: %w", i, err)
		}
		out = append(out, part)
	}
	return out, nil
}

// buildRevision is the VCS revision this binary was built from, "" when the
// build doesn't carry one.
func buildRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value
		}
	}
	return ""
}

// strandedScene names what sc holds over from a previous run, "" for a clean
// scene, which an order refreshes from the frame system service.
func strandedScene(sc *sceneState) string {
	var held []string
	if sc.heldItemAttached {
		held = append(held, "held item")
	}
	if sc.heldMilk != "" {
		held = append(held, "milk bottle "+sc.heldMilk)
	}
	if sc.heldSpice != "" {
		held = append(held, "spice shaker "+sc.heldSpice)
	}
	if sc.filterFrameLocked {
		held = append(held, "locked filter")
	}
	if sc.stagedGlassPlaced {
		held = append(held, "staged glass")
	}
	if sc.stagedMugPlaced {
		held = append(held, "staged mug")
	}
	return strings.Join(held, ", ")
}

// startOrderRecording opens the recording of o. It reads the arm and, in the
// background, every pose of every pose switch. Only the lease holder calls it.
func (s *beanjaminCoffee) startOrderRecording(ctx context.Context, o order.Order) {
	r := s.recorder
	if r == nil {
		return
	}
	logger := s.activeOrderLogger()
	cfg, err := json.Marshal(s.cfg)
	if err != nil {
		logger.Warnf("order recording: config: %v — not recording this order", err)
		return
	}
	sc := s.settledScene
	rec := &OrderRecording{
		FormatVersion: recordingFormatVersion,
		RecordedAt:    time.Now().UTC(),
		Revision:      buildRevision(),
		Order:         o,
		Config:        cfg,
		Start: RecordedStart{
			DoorOpenDegs:       sc.doorOpenDegs,
			HotWaterOpenDegs:   sc.hotWaterOpenDegs,
			ServingSlot:        s.servingSlot.get(),
			DirtyContainerSlot: s.dirtyContainerSlot.get(),
			ChocolateLever:     s.chocolateLever.get(),
			NextMugHook:        s.nextMugHook.get(),
			StrandedScene:      strandedScene(sc),
		},
		Switches: map[string]*RecordedSwitch{},
		Vision:   map[string][]RecordedVisionCall{},
	}
	inputs, err := s.arm.CurrentInputs(ctx)
	if err != nil {
		logger.Warnf("order recording: read arm: %v — not recording this order", err)
		return
	}
	rec.Start.ArmInputs = inputs

	r.mu.Lock()
	r.rec = rec
	r.gripperCmd = gripperCmdNone
	r.mu.Unlock()

	r.switchSnapshot.Add(1)
	go func() {
		defer r.switchSnapshot.Done()
		for _, sw := range s.poseSwitches() {
			if err := snapshotSwitch(ctx, sw); err != nil {
				logger.Warnf("order recording: %v", err)
			}
		}
	}()
}

// poseSwitches returns the configured pose switches.
func (s *beanjaminCoffee) poseSwitches() []toggleswitch.Switch {
	var out []toggleswitch.Switch
	for _, sw := range []toggleswitch.Switch{
		s.filterSw, s.clawsSw, s.cameraObserveSw, s.glassObserveSw, s.deliveryCartObserveSw,
	} {
		if sw != nil {
			out = append(out, sw)
		}
	}
	return out
}

// snapshotSwitch reads every pose of sw through it, so a recording switch
// records them.
func snapshotSwitch(ctx context.Context, sw toggleswitch.Switch) error {
	_, names, err := sw.GetNumberOfPositions(ctx, nil)
	if err != nil {
		return fmt.Errorf("switch %q positions: %w", sw.Name().ShortName(), err)
	}
	for _, name := range names {
		if _, err := sw.DoCommand(ctx, map[string]any{"get_pose_by_name": name}); err != nil {
			return fmt.Errorf("switch %q pose %q: %w", sw.Name().ShortName(), name, err)
		}
	}
	return nil
}

// finishOrderRecording closes the order's recording with its outcome and saves
// it under SaveMotionRequestsDir, tagged with the order ID.
func (s *beanjaminCoffee) finishOrderRecording(o order.Order, execErr error, failedStep string, took time.Duration) {
	r := s.recorder
	if r == nil {
		return
	}
	logger := s.activeOrderLogger()
	r.switchSnapshot.Wait()
	r.mu.Lock()
	rec := r.rec
	r.rec = nil
	r.mu.Unlock()
	if rec == nil || s.cfg.SaveMotionRequestsDir == "" {
		return
	}
	rec.Outcome = RecordedOutcome{FailedStep: failedStep, DurationSec: took.Seconds()}
	if execErr != nil {
		rec.Outcome.Error = execErr.Error()
	}
	dir := filepath.Join(s.cfg.SaveMotionRequestsDir, "tag="+o.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logger.Warnf("order recording: %v", err)
		return
	}
	path := filepath.Join(dir, time.Now().Format(planStampLayout)+recordingFileSuffix)
	if err := rec.Write(path); err != nil {
		logger.Warnf("order recording: %v", err)
		return
	}
	logger.Infof("saved order recording to %s", path)
}

// installRecorder wraps the dependencies an order reads from so they record
// into s.recorder.
func (s *beanjaminCoffee) installRecorder() {
	r := &orderRecorder{}
	s.recorder = r
	wrapSwitch := func(sw toggleswitch.Switch) toggleswitch.Switch {
		if sw == nil {
			return nil
		}
		return &recordingSwitch{Switch: sw, r: r}
	}
	s.filterSw = wrapSwitch(s.filterSw)
	s.clawsSw = wrapSwitch(s.clawsSw)
	s.cameraObserveSw = wrapSwitch(s.cameraObserveSw)
	s.glassObserveSw = wrapSwitch(s.glassObserveSw)
	s.deliveryCartObserveSw = wrapSwitch(s.deliveryCartObserveSw)
	wrapVision := func(v vision.Service) vision.Service {
		if v == nil {
			return nil
		}
		return &recordingVision{Service: v, r: r}
	}
	s.cupVision = wrapVision(s.cupVision)
	s.glassVision = wrapVision(s.glassVision)
	s.deliverySlotsVision = wrapVision(s.deliverySlotsVision)
	s.gripper = &recordingGripper{Gripper: s.gripper, r: r}
	s.fsSvc = &recordingFrameSystem{Service: s.fsSvc, r: r, logger: s.logger}
}

type recordingSwitch struct {
	toggleswitch.Switch
	r *orderRecorder
}

func (sw *recordingSwitch) DoCommand(ctx context.Context, cmd map[string]any) (map[string]any, error) {
	resp, err := sw.Switch.DoCommand(ctx, cmd)
	if name, ok := cmd["get_pose_by_name"].(string); ok && err == nil {
		sw.r.noteSwitchPose(sw.Name().ShortName(), name, resp)
	}
	return resp, err
}

func (sw *recordingSwitch) GetNumberOfPositions(ctx context.Context, extra map[string]any) (uint32, []string, error) {
	n, names, err := sw.Switch.GetNumberOfPositions(ctx, extra)
	if err == nil {
		sw.r.noteSwitchPositions(sw.Name().ShortName(), names)
	}
	return n, names, err
}

type recordingVision struct {
	vision.Service
	r *orderRecorder
}

func (v *recordingVision) GetObjectPointClouds(ctx context.Context, cameraName string, extra map[string]any) ([]*viz.Object, error) {
	objects, err := v.Service.GetObjectPointClouds(ctx, cameraName, extra)
	call := RecordedVisionCall{Method: visionMethodObjects}
	if err != nil {
		call.Error = err.Error()
	} else if call.Objects, err = recordedObjects(objects); err != nil {
		call.Error = "recording: " + err.Error()
		err = nil
	}
	v.r.noteVision(v.Name().ShortName(), call)
	return objects, err
}

func (v *recordingVision) GetDetections3D(ctx context.Context, cameraName string, extra map[string]any) ([]*detection3d.Detection, error) {
	dets, err := v.Service.GetDetections3D(ctx, cameraName, extra)
	call := RecordedVisionCall{Method: visionMethodDetections3D}
	if err != nil {
		call.Error = err.Error()
	} else if call.Detections, err = recordedDetections(dets); err != nil {
		call.Error = "recording: " + err.Error()
		err = nil
	}
	v.r.noteVision(v.Name().ShortName(), call)
	return dets, err
}

func recordedObjects(objects []*viz.Object) ([]RecordedObject, error) {
	out := make([]RecordedObject, 0, len(objects))
	for _, o := range objects {
		var obj RecordedObject
		if o.PointCloud != nil {
			var buf bytes.Buffer
			if err := pointcloud.ToPCD(o.PointCloud, &buf, pointcloud.PCDBinary); err != nil {
				return nil, err
			}
			obj.PCD = buf.Bytes()
		}
		if o.Geometry != nil {
			data, err := protojson.Marshal(o.Geometry.ToProtobuf())
			if err != nil {
				return nil, err
			}
			obj.Geometry = data
		}
		out = append(out, obj)
	}
	return out, nil
}

func recordedDetections(dets []*detection3d.Detection) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, 0, len(dets))
	for _, det := range dets {
		transforms, err := referenceframe.LinkInFramesToTransformsProtobuf(det.Transforms)
		if err != nil {
			return nil, err
		}
		p := &vispb.Detection3D{Transforms: transforms}
		for _, c := range det.Classifications {
			p.Classifications = append(p.Classifications, &vispb.Classification{ClassName: c.Label(), Confidence: c.Score()})
		}
		if det.Metadata != nil {
			if p.Metadata, err = structpb.NewStruct(det.Metadata); err != nil {
				return nil, err
			}
		}
		data, err := protojson.Marshal(p)
		if err != nil {
			return nil, err
		}
		out = append(out, data)
	}
	return out, nil
}

// recordingGripper counts a position-mode "set" as an Open: opening the jaws is
// the only thing the service uses it for (openAttempts).
type recordingGripper struct {
	gripper.Gripper
	r *orderRecorder
}

func (g *recordingGripper) Open(ctx context.Context, extra map[string]any) error {
	g.r.noteGripperCommand(gripperCmdOpen)
	return g.Gripper.Open(ctx, extra)
}

func (g *recordingGripper) Grab(ctx context.Context, extra map[string]any) (bool, error) {
	g.r.noteGripperCommand(gripperCmdGrab)
	return g.Gripper.Grab(ctx, extra)
}

func (g *recordingGripper) DoCommand(ctx context.Context, cmd map[string]any) (map[string]any, error) {
	if _, ok := cmd["set"]; ok {
		g.r.noteGripperCommand(gripperCmdOpen)
	}
	resp, err := g.Gripper.DoCommand(ctx, cmd)
	if _, ok := cmd["get"]; ok && err == nil {
		if pos, ok := resp["pos"].(float64); ok {
			g.r.noteGripperPos(pos)
		}
	}
	return resp, err
}

type recordingFrameSystem struct {
	framesystem.Service
	r      *orderRecorder
	logger logging.Logger
}

func (f *recordingFrameSystem) FrameSystemConfig(ctx context.Context) (*framesystem.Config, error) {
	cfg, err := f.Service.FrameSystemConfig(ctx)
	if err == nil {
		if rerr := f.r.noteFrameSystem(cfg); rerr != nil {
			f.logger.Warnf("order recording: %v", rerr)
		}
	}
	return cfg, err
}
