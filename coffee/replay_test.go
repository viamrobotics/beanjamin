package coffee

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/components/arm/kinematics"
	"go.viam.com/rdk/components/gripper"
	"go.viam.com/rdk/motionplan/armplanning"
	"go.viam.com/rdk/pointcloud"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
	"go.viam.com/rdk/testutils/inject"
	viz "go.viam.com/rdk/vision"
	"go.viam.com/rdk/vision/classification"
	"go.viam.com/rdk/vision/detection3d"

	"beanjamin/coffee/order"
)

// recorderOn returns a recorder with an order's recording open.
func recorderOn() *orderRecorder {
	return &orderRecorder{rec: &OrderRecording{
		Switches: map[string]*RecordedSwitch{},
		Vision:   map[string][]RecordedVisionCall{},
	}}
}

// roundTrip passes v through JSON, as a recording does between machine and
// replay.
func roundTrip[T any](t *testing.T, v T) T {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// The replayed jaws settle, after each Open and Grab, where the recorded jaws
// were last read before the next command.
func TestGripperReplaysWhereTheJawsSettled(t *testing.T) {
	reads := []float64{10, 300, 420, 700, 850, 5}
	live := inject.NewGripper("gripper")
	live.OpenFunc = func(context.Context, map[string]any) error { return nil }
	live.GrabFunc = func(context.Context, map[string]any) (bool, error) { return true, nil }
	live.DoFunc = func(context.Context, map[string]any) (map[string]any, error) {
		pos := reads[0]
		reads = reads[1:]
		return map[string]any{"pos": pos}, nil
	}
	r := recorderOn()
	g := &recordingGripper{Gripper: live, r: r}
	ctx := context.Background()
	get := func(g interface {
		DoCommand(context.Context, map[string]any) (map[string]any, error)
	},
	) float64 {
		t.Helper()
		resp, err := g.DoCommand(ctx, map[string]any{"get": true})
		if err != nil {
			t.Fatal(err)
		}
		return resp["pos"].(float64)
	}

	get(g)
	g.Grab(ctx, nil) //nolint:errcheck
	get(g)
	get(g)
	g.Open(ctx, nil) //nolint:errcheck
	get(g)
	get(g)
	g.Grab(ctx, nil) //nolint:errcheck
	get(g)

	rec := roundTrip(t, r.rec.Gripper)
	if *rec.StartPos != 10 || len(rec.GrabPos) != 2 || *rec.GrabPos[0] != 420 || *rec.GrabPos[1] != 5 ||
		len(rec.OpenPos) != 1 || *rec.OpenPos[0] != 850 {
		t.Fatalf("recorded %+v", rec)
	}

	in := &replayInputs{}
	replayed := replayGripper("gripper", rec, in)
	want := []struct {
		cmd string
		pos float64
	}{{"", 10}, {"grab", 420}, {"open", 850}, {"grab", 5}, {"grab", 5}}
	for i, w := range want {
		switch w.cmd {
		case "grab":
			replayed.Grab(ctx, nil) //nolint:errcheck
		case "open":
			replayed.Open(ctx, nil) //nolint:errcheck
		}
		if got := get(replayed); got != w.pos {
			t.Errorf("step %d (%s): pos %v, want %v", i, w.cmd, got, w.pos)
		}
	}
	if len(in.warnings) != 1 || !strings.Contains(in.warnings[0], "grab #3") {
		t.Errorf("warnings %q, want one about grab #3", in.warnings)
	}
}

// When the jaws open only on the position-mode retry, the replay stays shut on
// the Open and opens on the retry too.
func TestGripperReplaysThePositionModeRetry(t *testing.T) {
	const shut, open = 350.0, 840.0
	pos := shut
	live := inject.NewGripper("gripper")
	live.OpenFunc = func(context.Context, map[string]any) error { return nil }
	live.DoFunc = func(_ context.Context, cmd map[string]any) (map[string]any, error) {
		if _, ok := cmd["set"]; ok {
			pos = open
		}
		return map[string]any{"pos": pos}, nil
	}
	openWithRetry := func(g gripper.Gripper) []float64 {
		t.Helper()
		s := &beanjaminCoffee{gripper: g}
		var got []float64
		for _, attempt := range s.openAttempts()[:2] {
			if err := attempt.run(context.Background()); err != nil {
				t.Fatal(err)
			}
			pos, err := s.gripperPos(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, pos)
		}
		return got
	}

	r := recorderOn()
	want := openWithRetry(&recordingGripper{Gripper: live, r: r})
	in := &replayInputs{}
	got := openWithRetry(replayGripper("gripper", roundTrip(t, r.rec.Gripper), in))
	if !slices.Equal(got, want) || !slices.Equal(got, []float64{shut, open}) {
		t.Errorf("replayed %v, live %v, want %v", got, want, []float64{shut, open})
	}
	if len(in.warnings) != 0 {
		t.Errorf("warnings %q, want none", in.warnings)
	}
}

// A recording switch keeps every pose a snapshot reads, and the replay switch
// serves them by name.
func TestSwitchReplaysItsPoses(t *testing.T) {
	poses := map[string]map[string]any{
		"a": {"x": 1.0, "o_z": 1.0, "component_name": "claws"},
		"b": {"y": 2.0, "o_z": 1.0, "component_name": "claws"},
	}
	live := inject.NewSwitch("claws-switch")
	live.GetNumberOfPositionsFunc = func(context.Context, map[string]any) (uint32, []string, error) {
		return 2, []string{"a", "b"}, nil
	}
	live.DoFunc = func(_ context.Context, cmd map[string]any) (map[string]any, error) {
		return poses[cmd["get_pose_by_name"].(string)], nil
	}
	r := recorderOn()
	if err := snapshotSwitch(context.Background(), &recordingSwitch{Switch: live, r: r}); err != nil {
		t.Fatal(err)
	}
	rec := roundTrip(t, r.rec.Switches)

	sw := replaySwitch("claws-switch", rec["claws-switch"])
	_, names, err := sw.GetNumberOfPositions(context.Background(), nil)
	if err != nil || len(names) != 2 {
		t.Fatalf("positions %v, %v", names, err)
	}
	s := &beanjaminCoffee{}
	pd, err := s.fetchPose(context.Background(), sw, "b")
	if err != nil {
		t.Fatal(err)
	}
	if pd.pose.Point().Y != 2 || pd.componentName != "claws" {
		t.Errorf("pose b = %v in %q", pd.pose.Point(), pd.componentName)
	}
	if _, err := s.fetchPose(context.Background(), sw, "c"); err == nil {
		t.Error("an unrecorded pose resolved")
	}
}

// A replayed vision service answers with the recorded objects, in order, and
// fails once it runs out.
func TestVisionReplaysItsObjects(t *testing.T) {
	cloud := pointcloud.NewBasicEmpty()
	for _, p := range []r3.Vector{{X: 1}, {X: 2, Y: 1}, {X: 3, Z: 4}} {
		if err := cloud.Set(p, pointcloud.NewBasicData()); err != nil {
			t.Fatal(err)
		}
	}
	box, err := spatialmath.NewBox(spatialmath.NewPoseFromPoint(r3.Vector{X: 2, Y: 0.5, Z: 2}), r3.Vector{X: 2, Y: 1, Z: 4}, "cup")
	if err != nil {
		t.Fatal(err)
	}
	live := inject.NewVisionService("cup-vision")
	live.GetObjectPointCloudsFunc = func(context.Context, string, map[string]any) ([]*viz.Object, error) {
		return []*viz.Object{{PointCloud: cloud, Geometry: box}}, nil
	}
	r := recorderOn()
	v := &recordingVision{Service: live, r: r}
	if _, err := v.GetObjectPointClouds(context.Background(), "", nil); err != nil {
		t.Fatal(err)
	}
	tape := roundTrip(t, r.rec.Vision["cup-vision"])

	in := &replayInputs{}
	replayed := replayVision("cup-vision", tape, in)
	objects, err := replayed.GetObjectPointClouds(context.Background(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(objects) != 1 || objects[0].Size() != 3 {
		t.Fatalf("objects %v", objects)
	}
	if !spatialmath.GeometriesAlmostEqual(objects[0].Geometry, box) || objects[0].Geometry.Label() != "cup" {
		t.Errorf("geometry %v, want %v", objects[0].Geometry, box)
	}
	if _, err := replayed.GetObjectPointClouds(context.Background(), "", nil); err == nil {
		t.Error("a call past the recording answered")
	}
	if len(in.warnings) != 1 {
		t.Errorf("warnings %q, want one", in.warnings)
	}
}

func TestVisionReplaysItsDetections(t *testing.T) {
	tag := referenceframe.NewLinkInFrame("camera", spatialmath.NewPoseFromPoint(r3.Vector{X: 10, Y: 20, Z: 300}), "slot-3", nil)
	live := inject.NewVisionService("slots")
	live.GetDetections3DFunc = func(context.Context, string, map[string]any) ([]*detection3d.Detection, error) {
		return []*detection3d.Detection{{
			Transforms:      []*referenceframe.LinkInFrame{tag},
			Classifications: classification.Classifications{classification.NewClassification(0.9, "slot")},
			Metadata:        map[string]any{"tag_id": 3.0},
		}}, nil
	}
	r := recorderOn()
	v := &recordingVision{Service: live, r: r}
	if _, err := v.GetDetections3D(context.Background(), "", nil); err != nil {
		t.Fatal(err)
	}
	tape := roundTrip(t, r.rec.Vision["slots"])

	dets, err := replayVision("slots", tape, &replayInputs{}).GetDetections3D(context.Background(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(dets) != 1 || len(dets[0].Transforms) != 1 {
		t.Fatalf("detections %v", dets)
	}
	got := dets[0].Transforms[0]
	if got.Name() != "slot-3" || got.Parent() != "camera" || !spatialmath.PoseAlmostEqual(got.Pose(), tag.Pose()) {
		t.Errorf("transform %v, want %v", got, tag)
	}
	if dets[0].Classifications[0].Label() != "slot" || dets[0].Metadata["tag_id"] != 3.0 {
		t.Errorf("detection %+v", dets[0])
	}
}

// Asking a vision service for the other kind of answer than the recording has
// fails, rather than serving the wrong one.
func TestVisionRefusesTheWrongMethod(t *testing.T) {
	tape := []RecordedVisionCall{{Method: visionMethodDetections3D}}
	if _, err := replayVision("v", tape, &replayInputs{}).GetObjectPointClouds(context.Background(), "", nil); err == nil {
		t.Error("served detections as objects")
	}
}

// The frame system survives the recording: the arm keeps its kinematics.
func TestFrameSystemPartsRoundTrip(t *testing.T) {
	model, err := kinematics.ModelFromName(kinematics.XArm6, "arm")
	if err != nil {
		t.Fatal(err)
	}
	parts := []*referenceframe.FrameSystemPart{
		{FrameConfig: referenceframe.NewLinkInFrame(referenceframe.World, spatialmath.NewZeroPose(), "arm", nil), ModelFrame: model},
		{FrameConfig: referenceframe.NewLinkInFrame("arm", spatialmath.NewPoseFromPoint(r3.Vector{Z: 50}), "claws", nil)},
	}
	data, err := frameSystemPartsJSON(parts)
	if err != nil {
		t.Fatal(err)
	}
	back, err := frameSystemPartsFromJSON(roundTrip(t, data))
	if err != nil {
		t.Fatal(err)
	}
	fs, err := referenceframe.NewFrameSystem("replay", back, nil)
	if err != nil {
		t.Fatal(err)
	}
	if dof := len(fs.Frame("arm").DoF()); dof != 6 {
		t.Errorf("arm has %d DoF, want 6", dof)
	}
	if fs.Frame("claws") == nil {
		t.Error("claws frame lost")
	}
}

func TestMotionDrift(t *testing.T) {
	at := func(x float64) map[string]RecordedPose {
		return map[string]RecordedPose{"claws": {Parent: "world", X: x, OZ: 1}}
	}
	recorded := []RecordedMotion{{Label: "a", Goals: at(0)}, {Label: "b", Goals: at(0)}, {Label: "c", Goals: at(0)}}

	if drift := motionDrift(recorded, recorded); len(drift) != 0 {
		t.Errorf("identical motions drift: %v", drift)
	}
	replayed := []RecordedMotion{{Label: "a", Goals: at(0.2)}, {Label: "b", Goals: at(3)}, {Label: "x", Goals: at(0)}, {Label: "d"}}
	drift := motionDrift(recorded, replayed)
	if len(drift) != 3 {
		t.Fatalf("drift %v, want 3", drift)
	}
	if drift[0].Index != 1 || drift[0].Frame != "claws" || drift[0].DistMm < 2.9 {
		t.Errorf("drift[0] = %v", drift[0])
	}
	if drift[1].Index != 2 || !strings.Contains(drift[1].Note, `"c"`) {
		t.Errorf("drift[1] = %v", drift[1])
	}
	if drift[2].Index != 3 || !strings.Contains(drift[2].Note, "only in the replay") {
		t.Errorf("drift[2] = %v", drift[2])
	}
}

// A recorded motion keeps the goal of its last plan state.
func TestRecordedMotionKeepsItsGoal(t *testing.T) {
	goal := referenceframe.NewPoseInFrame("world", spatialmath.NewPose(r3.Vector{X: 100, Y: -50, Z: 300},
		&spatialmath.OrientationVectorDegrees{OZ: -1, Theta: 30}))
	req := &armplanning.PlanRequest{Goals: []*armplanning.PlanState{
		armplanning.NewPlanState(referenceframe.FrameSystemPoses{"claws": goal}, nil),
	}}
	m := recordedMotion(req, "approach", "Grinding", errors.New("no solution"))
	got, ok := m.Goals["claws"]
	if !ok || got.Parent != "world" || got.X != 100 {
		t.Fatalf("motion %+v", m)
	}
	if !spatialmath.PoseAlmostEqual(got.pose(), goal.Pose()) {
		t.Errorf("goal %v, want %v", got.pose(), goal.Pose())
	}
	if m.Error != "no solution" || m.Step != "Grinding" {
		t.Errorf("motion %+v", m)
	}
}

func TestRecordingWritesAndReads(t *testing.T) {
	rec := &OrderRecording{
		FormatVersion: recordingFormatVersion,
		Order:         order.Order{ID: "abc", Drink: "espresso", CustomerName: "Ada", CustomerEmail: "ada@example.com", Greeting: "Hi Ada"},
		Config:        json.RawMessage(`{"arm_name":"arm"}`),
	}
	rec.Scrub()
	for _, name := range []string{"r.json", "r.json.gz"} {
		path := filepath.Join(t.TempDir(), name)
		if err := rec.Write(path); err != nil {
			t.Fatal(err)
		}
		back, err := ReadOrderRecording(path)
		if err != nil {
			t.Fatal(err)
		}
		if back.Order.ID != "abc" || back.Order.CustomerName != "Replay" || back.Order.CustomerEmail != "" || back.Order.Greeting != "" {
			t.Errorf("%s: order %+v", name, back.Order)
		}
	}

	rec.FormatVersion = recordingFormatVersion + 1
	path := filepath.Join(t.TempDir(), "r.json")
	if err := rec.Write(path); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadOrderRecording(path); err == nil {
		t.Error("read a recording of another format")
	}
}

// A replay refuses an order that started from a stranded scene, which the
// recording can't rebuild.
func TestReplayRefusesAStrandedScene(t *testing.T) {
	rec := &OrderRecording{Start: RecordedStart{StrandedScene: "held item"}}
	if _, err := Replay(context.Background(), rec, ReplayOptions{}); err == nil || !strings.Contains(err.Error(), "held item") {
		t.Errorf("err = %v", err)
	}
}

func TestReplayCartAnswersInOrder(t *testing.T) {
	in := &replayInputs{cart: []bool{false, true}}
	if in.cartDocked() || !in.cartDocked() || in.cartDocked() {
		t.Error("cart answers out of order")
	}
	if len(in.warnings) != 1 {
		t.Errorf("warnings %q, want one", in.warnings)
	}
}
