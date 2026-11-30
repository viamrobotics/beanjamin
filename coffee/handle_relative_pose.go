package coffee

import (
	"context"
	"fmt"

	toggleswitch "go.viam.com/rdk/components/switch"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

const portafilterHandleFrame = "portafilter-handle"

var handleRelativePoses = []string{clawPoseFilterReleased, clawPoseCoffeeLockedFinal}

func (s *beanjaminCoffee) handleRelativePose(poseName string) (*RelativePose, string, bool) {
	switch poseName {
	case clawPoseFilterReleased:
		return s.cfg.FilterReleasedGripRelativePose, "filter_released_grip_relative_pose", true
	case clawPoseCoffeeLockedFinal:
		return s.cfg.CoffeeLockedFinalGripRelativePose, "coffee_locked_final_grip_relative_pose", true
	}
	return nil, "", false
}

func (s *beanjaminCoffee) isHandleRelativePose(sw toggleswitch.Switch, poseName string) bool {
	_, _, ok := s.handleRelativePose(poseName)
	return ok && sw != nil && sw == s.clawsSw
}

func (s *beanjaminCoffee) handleRelativeGripPoseData(ctx context.Context, poseName string) (*poseData, error) {
	rel, field, ok := s.handleRelativePose(poseName)
	if !ok {
		return nil, fmt.Errorf("resolve %q: not a portafilter-handle-relative pose", poseName)
	}
	if rel == nil {
		return nil, fmt.Errorf("resolve %q: %s is not configured", poseName, field)
	}
	locked, err := s.fetchPose(ctx, s.filterSw, filterPoseCoffeeLockedFinal)
	if err != nil {
		return nil, fmt.Errorf("resolve %q against the portafilter handle: %w", poseName, err)
	}
	filterToHandle, err := s.scene().filterToHandle()
	if err != nil {
		return nil, fmt.Errorf("resolve %q against the portafilter handle: %w", poseName, err)
	}
	handle := spatialmath.Compose(locked.pose, filterToHandle)
	return &poseData{
		pose:          spatialmath.Compose(handle, relativePoseToSpatial(rel)),
		refFrame:      locked.refFrame,
		componentName: gripPoint,
	}, nil
}

func (sc *sceneState) filterToHandle() (spatialmath.Pose, error) {
	if sc.fs == nil {
		return nil, fmt.Errorf("no frame system")
	}
	tf, err := sc.fs.Transform(
		referenceframe.NewZeroInputs(sc.fs).ToLinearInputs(),
		referenceframe.NewPoseInFrame(portafilterHandleFrame, spatialmath.NewZeroPose()),
		componentFilter,
	)
	if err != nil {
		return nil, fmt.Errorf("transform %q into %q: %w", portafilterHandleFrame, componentFilter, err)
	}
	return tf.(*referenceframe.PoseInFrame).Pose(), nil
}
