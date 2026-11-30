package coffee

import (
	"context"
	"fmt"

	"github.com/golang/geo/r3"
	toggleswitch "go.viam.com/rdk/components/switch"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"

	"beanjamin/coffee/geom"
)

var glassRelativePoseField = map[string]string{
	clawPosePourApproach:       "pour_approach_relative_pose",
	clawPosePour:               "pour_relative_pose",
	clawPoseMilkPourApproach:   "milk_pour_approach_relative_pose",
	clawPoseMilkPour:           "milk_pour_relative_pose",
	clawPoseSpiceShakeApproach: "spice_shake_approach_relative_pose",
	clawPoseSpiceShake:         "spice_shake_relative_pose",
}

func (s *beanjaminCoffee) glassRelativePose(poseName string) *RelativePose {
	switch poseName {
	case clawPosePourApproach:
		return s.cfg.PourApproachRelativePose
	case clawPosePour:
		return s.cfg.PourRelativePose
	case clawPoseMilkPourApproach:
		return s.cfg.MilkPourApproachRelativePose
	case clawPoseMilkPour:
		return s.cfg.MilkPourRelativePose
	case clawPoseSpiceShakeApproach:
		return s.cfg.SpiceShakeApproachRelativePose
	case clawPoseSpiceShake:
		return s.cfg.SpiceShakeRelativePose
	}
	return nil
}

func (s *beanjaminCoffee) resolvePose(ctx context.Context, sw toggleswitch.Switch, poseName string) (*poseData, error) {
	if s.isHandleRelativePose(sw, poseName) {
		return s.handleRelativeGripPoseData(ctx, poseName)
	}
	if field, ok := glassRelativePoseField[poseName]; ok && sw != nil && sw == s.clawsSw {
		rel := s.glassRelativePose(poseName)
		if rel == nil {
			return nil, fmt.Errorf("resolve %q: %s is not configured", poseName, field)
		}
		return s.glassRelativePoseData(poseName, rel)
	}
	return s.fetchPose(ctx, sw, poseName)
}

func (s *beanjaminCoffee) glassRelativePoseData(poseName string, rel *RelativePose) (*poseData, error) {
	if !s.scene().heldItemAttached {
		return nil, fmt.Errorf("resolve %q: no container is modeled in the gripper to pour from", poseName)
	}
	glass, err := s.scene().stagedGlassGeometry()
	if err != nil {
		return nil, fmt.Errorf("resolve %q against the staged glass: %w", poseName, err)
	}
	box := glass.ToProtobuf().GetBox()
	if box == nil || box.DimsMm == nil {
		return nil, fmt.Errorf("resolve %q against the staged glass: %q geometry is not a box", poseName, stagedGlassFrameName)
	}
	rim := glassRimCenter(glass.Pose(), box.DimsMm.Z)
	s.activeOrderLogger().Infof("resolving %q against the staged glass rim at %v", poseName, rim)
	return &poseData{
		pose:          geom.PoseRelativeTo(rim, relativePoseToSpatial(rel)),
		refFrame:      referenceframe.World,
		componentName: heldItemFrameName,
	}, nil
}

func (sc *sceneState) stagedGlassGeometry() (spatialmath.Geometry, error) {
	geos, err := sc.stagedGeometry(stagedGlass)
	if err != nil {
		return nil, err
	}
	return geos[0], nil
}

func (sc *sceneState) stagedGeometry(it stagedItem) ([]spatialmath.Geometry, error) {
	if !sc.stagedPlaced(it) || sc.fs == nil {
		return nil, fmt.Errorf("no %s is staged in the frame system", it.label)
	}
	frame := sc.fs.Frame(it.frame)
	if frame == nil {
		return nil, fmt.Errorf("no %q frame in the frame system", it.frame)
	}
	gif, err := frame.Geometries([]referenceframe.Input{})
	if err != nil {
		return nil, fmt.Errorf("get %q geometry: %w", it.frame, err)
	}
	geos := gif.Geometries()
	if len(geos) == 0 {
		return nil, fmt.Errorf("%q frame carries no geometry", it.frame)
	}
	return geos, nil
}

func glassRimCenter(glass spatialmath.Pose, heightMm float64) r3.Vector {
	return spatialmath.Compose(glass, spatialmath.NewPoseFromPoint(r3.Vector{Z: heightMm / 2})).Point()
}
