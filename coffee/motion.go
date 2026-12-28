package coffee

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/motionplan"
	"go.viam.com/rdk/motionplan/armplanning"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/robot/framesystem"
	"go.viam.com/rdk/spatialmath"

	"go.viam.com/rdk/components/arm"
	toggleswitch "go.viam.com/rdk/components/switch"
)

var errMotionPlanning = errors.New("motion planning failed")

var defaultApproachConstraint = &StepLinearConstraint{
	LineToleranceMm:          1,
	OrientationToleranceDegs: 2,
}

// pourConstraint keeps a pour pivot's held container within 5mm of the
// straight line between consecutive waypoints. Beyond bounding the drift, any linear constraint whose tighter
// tolerance is under 10 (mm or degrees) stops armplanning from falling back to
// cBiRTT between waypoints, and cBiRTT's free-form detours are what swing a
// full cup off the glass: a waypoint the planner cannot reach directly fails
// the pour instead. The 5° orientation bound is twice the deviation the
// 5°-per-waypoint slerp ever needs.
var pourConstraint = &StepLinearConstraint{
	LineToleranceMm:          5,
	OrientationToleranceDegs: 5,
}

func mergedCancelContext(ctx, cancelCtx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	// AfterFunc runs cancel on its own goroutine even when cancelCtx is already
	// done, so without this check the first call made with the merged context
	// could still see it live after the operator has cancelled.
	if cancelCtx.Err() != nil {
		cancel()
		return ctx, cancel
	}
	stop := context.AfterFunc(cancelCtx, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

const motionPlanTimeout = 15 * time.Second

func withPlanTimeout(opts *armplanning.PlannerOptions) *armplanning.PlannerOptions {
	if opts == nil {
		opts = armplanning.NewBasicPlannerOptions()
	}
	opts.Timeout = motionPlanTimeout.Seconds()
	opts.ReturnPartialPlan = false
	return opts
}

func planDuration(meta *armplanning.PlanMeta) time.Duration {
	if meta == nil {
		return 0
	}
	return meta.Duration.Round(time.Millisecond)
}

func (s *beanjaminCoffee) planMotion(ctx context.Context, req *armplanning.PlanRequest, label string) (motionplan.Plan, error) {
	logger := s.activeOrderLogger()
	req.PlannerOptions = withPlanTimeout(req.PlannerOptions)

	plan, meta, err := armplanning.PlanMotion(ctx, logger, req)
	s.savePlanRequestAndResponse(req, plan, label, err)
	if err != nil {
		return nil, fmt.Errorf("%w (%s, after %s): %w", errMotionPlanning, label, planDuration(meta), err)
	}
	logger.Infof("planned %s in %s", label, planDuration(meta))
	return plan, nil
}

func (s *beanjaminCoffee) armInputs(plan motionplan.Plan, label string) ([][]referenceframe.Input, error) {
	positions, err := plan.Trajectory().GetFrameInputs(s.cfg.ArmName)
	if err != nil {
		return nil, fmt.Errorf("get frame inputs from %s plan: %w", label, err)
	}
	return positions, nil
}

func (s *beanjaminCoffee) planTrajectory(ctx context.Context, req *armplanning.PlanRequest, label string) ([][]referenceframe.Input, error) {
	plan, err := s.planMotion(ctx, req, label)
	if err != nil {
		return nil, err
	}
	return s.armInputs(plan, label)
}

const freeMoveCollisionBufferMM = 2.0

func freeMovePlannerOptions() *armplanning.PlannerOptions {
	opts := armplanning.NewBasicPlannerOptions()
	opts.CollisionBufferMM = freeMoveCollisionBufferMM
	return opts
}

func plannerOptionsForConstraint(lc *StepLinearConstraint) *armplanning.PlannerOptions {
	if lc != nil {
		return nil
	}
	return freeMovePlannerOptions()
}

const (
	defaultSlowMovementVelDegsPerSec  = 25.0
	defaultSlowMovementAccDegsPerSec2 = 25.0
)

func (s *beanjaminCoffee) moveOptions(speed moveSpeed) *StepMoveOptions {
	switch speed {
	case speedSlow:
		return s.slowMoveOptions()
	case speedSpillagePrevention:
		return s.spillagePreventionMoveOptions()
	case speedPour:
		return s.pourMoveOptions()
	default:
		return nil
	}
}

func (s *beanjaminCoffee) slowMoveOptions() *StepMoveOptions {
	return &StepMoveOptions{
		MaxVelDegsPerSec:  orDefault(s.cfg.SlowMovementVelDegsPerSec, defaultSlowMovementVelDegsPerSec),
		MaxAccDegsPerSec2: orDefault(s.cfg.SlowMovementAccDegsPerSec2, defaultSlowMovementAccDegsPerSec2),
	}
}

func (s *beanjaminCoffee) spillagePreventionMoveOptions() *StepMoveOptions {
	slow := s.slowMoveOptions()
	return &StepMoveOptions{
		MaxVelDegsPerSec:  orDefault(s.cfg.SpillagePreventionVelDegsPerSec, slow.MaxVelDegsPerSec),
		MaxAccDegsPerSec2: orDefault(s.cfg.SpillagePreventionAccDegsPerSec2, slow.MaxAccDegsPerSec2),
	}
}

type poseData struct {
	pose          spatialmath.Pose
	refFrame      string
	componentName string
}

func (s *beanjaminCoffee) fetchPose(ctx context.Context, sw toggleswitch.Switch, poseName string) (*poseData, error) {
	if sw == nil {
		return nil, fmt.Errorf("get pose %q: no pose switch configured", poseName)
	}
	resp, err := sw.DoCommand(ctx, map[string]any{
		"get_pose_by_name": poseName,
	})
	if err != nil {
		return nil, fmt.Errorf("get pose %q from %q: %w", poseName, sw.Name().ShortName(), err)
	}

	x, _ := resp["x"].(float64)
	y, _ := resp["y"].(float64)
	z, _ := resp["z"].(float64)
	oX, _ := resp["o_x"].(float64)
	oY, _ := resp["o_y"].(float64)
	oZ, _ := resp["o_z"].(float64)
	theta, _ := resp["theta"].(float64)
	refFrame, _ := resp["reference_frame"].(string)
	if refFrame == "" {
		refFrame = referenceframe.World
	}
	componentName, _ := resp["component_name"].(string)

	pose := spatialmath.NewPose(
		r3.Vector{X: x, Y: y, Z: z},
		&spatialmath.OrientationVectorDegrees{OX: oX, OY: oY, OZ: oZ, Theta: theta},
	)

	return &poseData{pose: pose, refFrame: refFrame, componentName: componentName}, nil
}

func (s *beanjaminCoffee) armOnlyInputs(ctx context.Context) (*referenceframe.FrameSystem, referenceframe.FrameSystemInputs, error) {
	if err := s.settle(); err != nil {
		return nil, nil, err
	}
	logger := s.activeOrderLogger()
	fsInputs := referenceframe.NewZeroInputs(s.scene().fs)

	armInputs, err := s.arm.CurrentInputs(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("get current inputs: %w", err)
	}

	logger.Debugf("currentInputs: arm=%q, armInputsLen=%d", s.cfg.ArmName, len(armInputs))
	fsInputs[s.cfg.ArmName] = armInputs

	return s.scene().fs, fsInputs, nil
}

func (s *beanjaminCoffee) expectedInputs(ctx context.Context) (referenceframe.FrameSystemInputs, error) {
	if s.run != nil && s.run.chunk.hasMotions() {
		if err := s.flushChunk(); err != nil {
			return nil, err
		}
	}
	if inputs := s.scene().inputs; inputs != nil {
		return inputs, nil
	}
	_, inputs, err := s.armOnlyInputs(ctx)
	return inputs, err
}

func (s *beanjaminCoffee) lockFilterFrame(ctx context.Context) error {
	at, err := s.expectedPlacement(ctx)
	if err != nil {
		return err
	}
	var worldPose spatialmath.Pose
	var descendants int
	if err := s.editScene(func(sc *sceneState) error {
		var err error
		worldPose, descendants, err = sc.lockFilter(at)
		return err
	}); err != nil {
		return err
	}
	s.activeOrderLogger().Infof("locked filter frame at world pose %v (%d descendants preserved)", worldPose.Point(), descendants)
	return nil
}

func (sc *sceneState) lockFilter(at placement) (spatialmath.Pose, int, error) {
	const filterFrameName = componentFilter

	filterFrame := sc.fs.Frame(filterFrameName)
	if filterFrame == nil {
		return nil, 0, fmt.Errorf("frame %q not found in frame system", filterFrameName)
	}

	filterPIF := referenceframe.NewPoseInFrame(filterFrameName, spatialmath.NewZeroPose())
	tf, err := at.transform(sc.fs, filterPIF, referenceframe.World)
	if err != nil {
		return nil, 0, fmt.Errorf("transform filter to world: %w", err)
	}
	worldPose := tf.(*referenceframe.PoseInFrame).Pose()

	// The RDK places part geometry on the "<name>_origin" frame (a
	// tailGeometryStaticFrame), not on the model frame. We read it from there
	// and use the frame system's Transform to convert it to world coordinates,
	// which correctly applies only the parent-to-world transform (the RDK
	// skips the frame's own transform for GeometriesInFrame objects).
	filterOriginFrameName := filterFrameName + "_origin"
	originFrame := sc.fs.Frame(filterOriginFrameName)
	if originFrame == nil {
		return nil, 0, fmt.Errorf("frame %q not found in frame system", filterOriginFrameName)
	}
	originGeos, err := originFrame.Geometries([]referenceframe.Input{})
	if err != nil {
		return nil, 0, fmt.Errorf("get geometries from %q: %w", filterOriginFrameName, err)
	}
	geos := originGeos.Geometries()
	if len(geos) == 0 {
		return nil, 0, fmt.Errorf("no geometry found on frame %q", filterOriginFrameName)
	}
	// Transform the geometry to world coordinates via the frame system so that
	// the parent-to-world transform is applied correctly.  We cannot simply call
	// geom.Transform(worldPose) because Geometries() on a tailGeometryStaticFrame
	// already pre-applies the origin offset — composing worldPose on top would
	// double-count it.
	worldGeoTF, err := at.transform(sc.fs, referenceframe.NewGeometriesInFrame(filterOriginFrameName, geos),
		referenceframe.World,
	)
	if err != nil {
		return nil, 0, fmt.Errorf("transform filter geometry to world: %w", err)
	}
	worldGeos := worldGeoTF.(*referenceframe.GeometriesInFrame).Geometries()
	if len(worldGeos) == 0 {
		return nil, 0, fmt.Errorf("no geometry after transforming %q to world", filterOriginFrameName)
	}
	worldGeom := worldGeos[0]

	descendants := collectDescendants(sc.fs, filterFrameName)

	// Also remove the companion "filter_origin" frame that the RDK creates
	// for every part — it carries the collision geometry and must not remain
	// attached to the arm.
	sc.fs.RemoveFrame(filterFrame)
	if filterOriginFrame := sc.fs.Frame(filterOriginFrameName); filterOriginFrame != nil {
		sc.fs.RemoveFrame(filterOriginFrame)
	}

	newFrame, err := referenceframe.NewStaticFrameWithGeometry(filterFrameName, worldPose, worldGeom)
	if err != nil {
		return nil, 0, fmt.Errorf("create static filter frame: %w", err)
	}
	if err := sc.fs.AddFrame(newFrame, sc.fs.World()); err != nil {
		return nil, 0, fmt.Errorf("add filter frame to world: %w", err)
	}

	for _, d := range descendants {
		parent := sc.fs.Frame(d.parentName)
		if err := sc.fs.AddFrame(d.frame, parent); err != nil {
			return nil, 0, fmt.Errorf("re-add descendant %q under %q: %w", d.frame.Name(), d.parentName, err)
		}
	}

	sc.filterFrameLocked = true
	return worldPose, len(descendants), nil
}

func (s *beanjaminCoffee) resetFrameSystem(ctx context.Context) error {
	sc := s.scene()
	return s.rebuildScene(ctx, sc.doorOpenDegs, sc.hotWaterOpenDegs, sc.iceFlapOpen)
}

func (s *beanjaminCoffee) rebuildScene(ctx context.Context, doorOpenDegs, hotWaterOpenDegs float64, iceFlapOpen bool) error {
	logger := s.activeOrderLogger()
	fs, err := framesystem.NewFromService(ctx, s.fsSvc, nil)
	if err != nil {
		return fmt.Errorf("rebuild frame system: %w", err)
	}
	if err := applyJointLimits(logger, fs, s.cfg.InputRangeOverride); err != nil {
		return fmt.Errorf("re-apply joint limits: %w", err)
	}
	if doorOpenDegs != 0 {
		base, berr := doorBasePose(fs)
		if berr != nil {
			return fmt.Errorf("re-apply fridge door angle: %w", berr)
		}
		if derr := setHingeTheta(fs, frameFridgeDoor, base, doorOpenDegs); derr != nil {
			return fmt.Errorf("re-apply fridge door angle: %w", derr)
		}
		logger.Infof("frame system rebuilt with fridge door held open at %.1f°", doorOpenDegs)
	}
	if hotWaterOpenDegs != 0 {
		base, berr := hingeBasePose(fs, frameHotWaterHinge)
		if berr != nil {
			return fmt.Errorf("re-apply hot water lever angle: %w", berr)
		}
		if lerr := setHingeTheta(fs, frameHotWaterHinge, base, hotWaterOpenDegs); lerr != nil {
			return fmt.Errorf("re-apply hot water lever angle: %w", lerr)
		}
		logger.Infof("frame system rebuilt with the hot water lever held open at %.1f°", hotWaterOpenDegs)
	}
	s.publishScene(&sceneState{fs: fs, inputs: s.scene().inputs, doorOpenDegs: doorOpenDegs, hotWaterOpenDegs: hotWaterOpenDegs, iceFlapOpen: iceFlapOpen})
	return nil
}

func (s *beanjaminCoffee) refreshFrameSystemIfClean(ctx context.Context) error {
	sc := s.scene()
	if sc.heldItemAttached || sc.heldMilk != "" || sc.heldSpice != "" || sc.filterFrameLocked || sc.stagedGlassPlaced || sc.stagedMugPlaced {
		return nil
	}
	if err := s.resetFrameSystem(ctx); err != nil {
		return err
	}
	s.activeOrderLogger().Infof("refreshed frame system from service")
	return nil
}

func (s *beanjaminCoffee) dropFilter() (func(), error) {
	if s.scene().filterFrameLocked {
		return func() {}, nil
	}
	detached, err := s.detachFilterFrame()
	if err != nil {
		return nil, err
	}
	return func() {
		if err := s.reattachFilterFrame(detached); err != nil {
			s.activeOrderLogger().Errorf("%v — the frame system no longer models the portafilter; run reset_world before brewing", err)
		}
	}, nil
}

func (s *beanjaminCoffee) detachFilterFrame() ([]descendantEntry, error) {
	var removed []descendantEntry
	if err := s.editScene(func(sc *sceneState) error {
		var err error
		removed, err = sc.detachFilter()
		return err
	}); err != nil {
		return nil, err
	}
	if len(removed) == 0 {
		return nil, nil
	}
	s.activeOrderLogger().Infof("detached %q from the frame system (%d frames) for this action", componentFilter, len(removed))
	return removed, nil
}

func (sc *sceneState) detachFilter() ([]descendantEntry, error) {
	if sc.filterFrameLocked {
		return nil, fmt.Errorf("detach filter: the filter frame is locked into the machine, so it is not on the arm; unlock_portafilter first")
	}
	// RemoveFrame takes descendants with it, and the RDK parents the model frame
	// under its "_origin", so the origin carries the whole part away.
	var removed []descendantEntry
	for _, name := range []string{componentFilter + "_origin", componentFilter} {
		root := sc.fs.Frame(name)
		if root == nil {
			continue
		}
		parent, err := sc.fs.Parent(root)
		if err != nil {
			return nil, fmt.Errorf("detach filter: parent of %q: %w", name, err)
		}
		removed = append(removed, descendantEntry{root, parent.Name()})
		removed = append(removed, collectDescendants(sc.fs, name)...)
		sc.fs.RemoveFrame(root)
	}
	return removed, nil
}

func (s *beanjaminCoffee) reattachFilterFrame(removed []descendantEntry) error {
	if len(removed) == 0 {
		return nil
	}
	if err := s.editScene(func(sc *sceneState) error { return sc.reattachFilter(removed) }); err != nil {
		return err
	}
	s.activeOrderLogger().Infof("reattached %q to the frame system (%d frames)", componentFilter, len(removed))
	return nil
}

func (sc *sceneState) reattachFilter(removed []descendantEntry) error {
	for _, e := range removed {
		if sc.fs.Frame(e.frame.Name()) != nil {
			continue
		}
		parent := sc.fs.Frame(e.parentName)
		if parent == nil {
			return fmt.Errorf("reattach filter: parent %q is gone, cannot restore %q", e.parentName, e.frame.Name())
		}
		if err := sc.fs.AddFrame(e.frame, parent); err != nil {
			return fmt.Errorf("reattach filter: add %q under %q: %w", e.frame.Name(), e.parentName, err)
		}
	}
	return nil
}

func (s *beanjaminCoffee) unlockFilterFrame(ctx context.Context) error {
	logger := s.activeOrderLogger()
	if err := s.resetFrameSystem(ctx); err != nil {
		return err
	}
	logger.Infof("unlocked filter frame, frame system restored from service")
	return nil
}

type descendantEntry struct {
	frame      referenceframe.Frame
	parentName string
}

func collectDescendants(fs *referenceframe.FrameSystem, rootName string) []descendantEntry {
	var descendants []descendantEntry
	queue := []string{rootName}
	for len(queue) > 0 {
		parentName := queue[0]
		queue = queue[1:]
		for _, name := range fs.FrameNames() {
			f := fs.Frame(name)
			p, err := fs.Parent(f)
			if err != nil || p.Name() != parentName {
				continue
			}
			descendants = append(descendants, descendantEntry{f, parentName})
			queue = append(queue, name)
		}
	}
	return descendants
}

var fakeMissingFrames = []string{"gripper:claws", "gripper:case-gripper"}

func (s *beanjaminCoffee) filterFakeModeCollisions(acs []AllowedCollision) []AllowedCollision {
	logger := s.activeOrderLogger()
	if !s.cfg.FakeMode {
		return acs
	}
	out := make([]AllowedCollision, 0, len(acs))
	for _, ac := range acs {
		if slices.Contains(fakeMissingFrames, ac.Frame1) || slices.Contains(fakeMissingFrames, ac.Frame2) {
			logger.Debugf("fake mode: dropping allowed collision %s <-> %s", ac.Frame1, ac.Frame2)
			continue
		}
		out = append(out, ac)
	}
	return out
}

func buildConstraints(lc *StepLinearConstraint, allowedCollisions []AllowedCollision) *motionplan.Constraints {
	if lc == nil && len(allowedCollisions) == 0 {
		return nil
	}
	constraints := &motionplan.Constraints{}
	if lc != nil {
		constraints.LinearConstraint = []motionplan.LinearConstraint{
			{
				LineToleranceMm:          lc.LineToleranceMm,
				OrientationToleranceDegs: lc.OrientationToleranceDegs,
			},
		}
	}
	if len(allowedCollisions) > 0 {
		allows := make([]motionplan.CollisionSpecificationAllowedFrameCollisions, len(allowedCollisions))
		for i, ac := range allowedCollisions {
			allows[i] = motionplan.CollisionSpecificationAllowedFrameCollisions{
				Frame1: ac.Frame1,
				Frame2: ac.Frame2,
			}
		}
		constraints.CollisionSpecification = []motionplan.CollisionSpecification{
			{Allows: allows},
		}
	}
	return constraints
}

func withPathOrientationConstraint(constraints *motionplan.Constraints, degs float64) *motionplan.Constraints {
	if degs <= 0 {
		return constraints
	}
	if constraints == nil {
		constraints = &motionplan.Constraints{}
	}
	constraints.OrientationConstraint = append(constraints.OrientationConstraint,
		motionplan.OrientationConstraint{OrientationToleranceDegs: degs})
	return constraints
}

func buildMoveOptions(opts *StepMoveOptions) *arm.MoveOptions {
	if opts == nil {
		return nil
	}
	return &arm.MoveOptions{
		MaxVelRads: opts.MaxVelDegsPerSec * math.Pi / 180.0,
		MaxAccRads: opts.MaxAccDegsPerSec2 * math.Pi / 180.0,
	}
}

const (
	tagPlanningSuccess = "planning_success"
	tagPlanningFailure = "planning_failure"
)

const planStampLayout = "20060102_150405.000"

func (s *beanjaminCoffee) savePlanRequestAndResponse(req *armplanning.PlanRequest, plan motionplan.Plan, label string, planErr error) {
	s.savePlanFile(req, plan, label, planErr, time.Now().Format(planStampLayout)+"_"+label)
}

func (s *beanjaminCoffee) savePlanFile(req *armplanning.PlanRequest, plan motionplan.Plan, label string, planErr error, name string) {
	logger := s.activeOrderLogger()
	step, _ := s.currentStep.Load().(string)
	s.recorder.noteMotion(req, label, step, planErr)
	dir := s.cfg.SaveMotionRequestsDir
	if dir == "" {
		return
	}
	outcome := tagPlanningSuccess
	if planErr != nil {
		outcome = tagPlanningFailure
	}
	orderID := s.queue.CurrentID()
	tagDir := planRequestTagDir(dir, orderID, step, label, outcome)
	if err := os.MkdirAll(tagDir, 0o755); err != nil {
		logger.Warnf("save plan request: create dir: %v", err)
		return
	}
	filename := filepath.Join(tagDir, name+".json")
	if err := req.WriteRequestAndResponseToFile(filename, plan); err != nil {
		logger.Warnf("save plan request: %v", err)
		return
	}
	logger.Infof("saved plan request+response (%s) to %s", outcome, filename)
}

// planRequestTagDir nests the file under tag=<value> directories — order ID,
// step, motion label, and planning outcome — which the Viam data manager reads
// on sync to tag the uploaded file (see inferTagsAndDatasetIDsFromPath), making
// it filterable on the data page. Empty values (e.g. a plan issued outside an
// order) are skipped.
func planRequestTagDir(baseDir, orderID, step, label, outcome string) string {
	parts := []string{baseDir}
	for _, tag := range []string{orderID, stepTag(step), "motion_" + label, outcome} {
		if tag == "" {
			continue
		}
		parts = append(parts, "tag="+tag)
	}
	return filepath.Join(parts...)
}

func stepTag(step string) string {
	if slug := slugify(step); slug != "" {
		return "step_" + slug
	}
	return ""
}

func slugify(s string) string {
	var b strings.Builder
	pendingUnderscore := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if pendingUnderscore && b.Len() > 0 {
				b.WriteByte('_')
			}
			pendingUnderscore = false
			b.WriteRune(r)
			continue
		}
		pendingUnderscore = true
	}
	return b.String()
}

func (s *beanjaminCoffee) moveToRawPose(ctx context.Context, pd *poseData, lc *StepLinearConstraint, allowedCollisions []AllowedCollision, speed moveSpeed) error {
	return s.addMotion(ctx, context.Background(), "raw pose", chunkOp{},
		func(start referenceframe.FrameSystemInputs) (*motionRequest, error) {
			return s.rawMotion("raw pose", pd, lc, 0, allowedCollisions, speed, start)
		})
}

func (s *beanjaminCoffee) planToRawPose(
	ctx context.Context,
	startInputs referenceframe.FrameSystemInputs,
	pd *poseData,
	lc *StepLinearConstraint,
	orientTolDegs float64,
	allowedCollisions []AllowedCollision,
) (motionplan.Plan, error) {
	m, err := s.rawMotion("raw pose", pd, lc, orientTolDegs, allowedCollisions, speedArmDefault, startInputs)
	if err != nil {
		return nil, err
	}
	return s.planMotion(ctx, m.req, m.label)
}

func (s *beanjaminCoffee) executePlan(ctx context.Context, plan motionplan.Plan, speed moveSpeed) error {
	positions, err := s.armInputs(plan, "move")
	if err != nil {
		return err
	}
	return s.arm.MoveThroughJointPositions(ctx, positions, buildMoveOptions(s.moveOptions(speed)), nil)
}

func (s *beanjaminCoffee) planEndArmInputs(plan motionplan.Plan) ([]referenceframe.Input, error) {
	positions, err := s.armInputs(plan, "move")
	if err != nil {
		return nil, err
	}
	if len(positions) == 0 {
		return nil, fmt.Errorf("plan has an empty trajectory")
	}
	return positions[len(positions)-1], nil
}

func (s *beanjaminCoffee) withArmInputs(base referenceframe.FrameSystemInputs, armInputs []referenceframe.Input) referenceframe.FrameSystemInputs {
	out := make(referenceframe.FrameSystemInputs, len(base))
	maps.Copy(out, base)
	out[s.cfg.ArmName] = armInputs
	return out
}

const pivotMmPerStep = 5.0

func pivotSeedPoint(start, end, actual r3.Vector) (r3.Vector, float64) {
	seg := end.Sub(start)
	seed := start
	if lenSq := seg.Norm2(); lenSq > 0 {
		t := min(max(actual.Sub(start).Dot(seg)/lenSq, 0), 1)
		seed = start.Add(seg.Mul(t))
	}
	return seed, actual.Sub(seed).Norm()
}

func computeCircularPoses(centerPose spatialmath.Pose, radiusMm float64, pointsPerRev int) []spatialmath.Pose {
	center := centerPose.Point()
	poses := make([]spatialmath.Pose, pointsPerRev)
	for i := range pointsPerRev {
		angle := 2 * math.Pi * float64(i) / float64(pointsPerRev)
		offset := r3.Vector{X: radiusMm * math.Cos(angle), Y: radiusMm * math.Sin(angle), Z: 0}
		poses[i] = spatialmath.NewPose(center.Add(offset), centerPose.Orientation())
	}
	return poses
}

const (
	arcRadiusToleranceMm = 3.0
	arcHeightToleranceMm = 1.0
	minArcRadiusMm       = 1.0
)

// computeArcPoses returns the waypoints after from, ending on to, of the
// shorter circular arc between them around the vertical axis through center.
// Height and radius are interpolated across the small mismatch the
// tolerances allow; orientation is slerped from from's to to's.
func computeArcPoses(from, to spatialmath.Pose, center r3.Vector, degreesPerStep float64) ([]spatialmath.Pose, error) {
	a, b := from.Point(), to.Point()
	if dz := math.Abs(a.Z - b.Z); dz > arcHeightToleranceMm {
		return nil, fmt.Errorf("the arc's ends differ in height by %.1f mm (tolerance %.0f): they must lie in one horizontal plane", dz, arcHeightToleranceMm)
	}
	ra := math.Hypot(a.X-center.X, a.Y-center.Y)
	rb := math.Hypot(b.X-center.X, b.Y-center.Y)
	if ra < minArcRadiusMm || rb < minArcRadiusMm {
		return nil, fmt.Errorf("an arc end sits on the center axis (radii %.1f and %.1f mm)", ra, rb)
	}
	if dr := math.Abs(ra - rb); dr > arcRadiusToleranceMm {
		return nil, fmt.Errorf("the arc's ends are %.1f and %.1f mm from the center axis (tolerance %.0f mm): they must lie on one circle around it", ra, rb, arcRadiusToleranceMm)
	}
	angA := math.Atan2(a.Y-center.Y, a.X-center.X)
	sweep := math.Remainder(math.Atan2(b.Y-center.Y, b.X-center.X)-angA, 2*math.Pi)
	steps := max(1, int(math.Ceil(math.Abs(sweep)*180/math.Pi/degreesPerStep)))
	poses := make([]spatialmath.Pose, steps)
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		ang, r := angA+sweep*t, ra+(rb-ra)*t
		p := r3.Vector{X: center.X + r*math.Cos(ang), Y: center.Y + r*math.Sin(ang), Z: a.Z + (b.Z-a.Z)*t}
		poses[i-1] = spatialmath.NewPose(p, spatialmath.Interpolate(from, to, t).Orientation())
	}
	poses[steps-1] = to
	return poses, nil
}

// noSpillOrientationToleranceDegs caps how far the carried container's
// orientation may stray from the slerp between the carry's start and its goal.
// RDK checks this along the whole path as a tube of this width around that
// direct reorientation, so a single start-to-goal segment is enough to hold the
// drink near level for the entire traverse.
const noSpillOrientationToleranceDegs = 15.0

func withNoSpillOrientationConstraint(constraints *motionplan.Constraints) *motionplan.Constraints {
	if constraints == nil {
		constraints = &motionplan.Constraints{}
	}
	constraints.OrientationConstraint = append(constraints.OrientationConstraint,
		motionplan.OrientationConstraint{OrientationToleranceDegs: noSpillOrientationToleranceDegs, IgnoreTheta: true})
	return constraints
}

func (s *beanjaminCoffee) carryHeldLevel(ctx context.Context, dest *poseData, allowedCollisions []AllowedCollision, speed moveSpeed) error {
	return s.addMotion(ctx, context.Background(), "carry", chunkOp{},
		func(start referenceframe.FrameSystemInputs) (*motionRequest, error) {
			return s.carryMotion("carry", dest, allowedCollisions, speed, start)
		})
}

// minPivotThetaRads is the smallest authored rotation an overshoot direction
// can be derived from. Below it QuatToR4AA's axis is numerical noise (it falls
// back to a hardcoded +Z), so continuing "along the same axis" is meaningless.
const minPivotThetaRads = 1e-3

// The extra rotation pre-multiplies because QuatBetween is a left difference
// (q2 * conj(q1)) — the axis is expressed in the poses' shared reference frame,
// not the tool's body frame.
func pivotOvershootPose(startPose, endPose spatialmath.Pose, degrees float64) (spatialmath.Pose, error) {
	aa := spatialmath.OrientationBetween(startPose.Orientation(), endPose.Orientation()).AxisAngles()
	// AxisAngles reports the same rotation as either (axis, +θ) or (-axis, -θ).
	// Normalize to a positive angle so `degrees` continues the travel direction
	// instead of silently reversing into it. Same signed-Theta trap that
	// computePivotPoses guards against with math.Abs.
	if aa.Theta < 0 {
		aa = &spatialmath.R4AA{Theta: -aa.Theta, RX: -aa.RX, RY: -aa.RY, RZ: -aa.RZ}
	}
	if aa.Theta < minPivotThetaRads {
		return nil, fmt.Errorf("rotation is %.5f rad, too small to derive an overshoot axis", aa.Theta)
	}
	extra := spatialmath.NewPoseFromOrientation(&spatialmath.R4AA{
		Theta: degrees * math.Pi / 180.0, RX: aa.RX, RY: aa.RY, RZ: aa.RZ,
	})
	rotated := spatialmath.Compose(extra, spatialmath.NewPoseFromOrientation(endPose.Orientation()))
	return spatialmath.NewPose(endPose.Point(), rotated.Orientation()), nil
}

func computePivotPoses(logger logging.Logger, startPose, endPose spatialmath.Pose, degreesPerStep float64) []spatialmath.Pose {
	diff := spatialmath.OrientationBetween(startPose.Orientation(), endPose.Orientation())
	// AxisAngles().Theta is signed: the axis/angle pair can come back as
	// (axis, +θ) or (-axis, -θ) depending on the rotation. Use the magnitude so a
	// negative angle doesn't collapse numSteps to 1 (max(1, round(negative)) == 1),
	// which would degenerate the pivot into a single straight-to-goal waypoint.
	totalRadians := math.Abs(diff.AxisAngles().Theta)
	totalDegrees := totalRadians * 180.0 / math.Pi

	totalMm := endPose.Point().Sub(startPose.Point()).Norm()

	numSteps := max(1, int(math.Round(totalDegrees/degreesPerStep)), int(math.Round(totalMm/pivotMmPerStep)))

	logger.Infof("pivot: %.1f° rotation, %.1f mm translation (%d steps, max %.1f°/step, %.1f mm/step)",
		totalDegrees, totalMm, numSteps, degreesPerStep, pivotMmPerStep)

	poses := make([]spatialmath.Pose, numSteps+1)
	for i := 0; i <= numSteps; i++ {
		t := float64(i) / float64(numSteps)
		poses[i] = spatialmath.Interpolate(startPose, endPose, t)
	}
	return poses
}
