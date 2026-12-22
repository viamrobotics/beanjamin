package coffee

import (
	"context"
	"testing"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/robot/framesystem"
	"go.viam.com/rdk/spatialmath"
	"go.viam.com/rdk/testutils/inject"
)

func coffeeWithDoorAndLeverOpen(t *testing.T) *beanjaminCoffee {
	t.Helper()
	s, _ := newTestCoffee(t, nil)
	doorLink := referenceframe.NewLinkInFrame(referenceframe.World,
		spatialmath.NewPoseFromPoint(r3.Vector{X: 500}), frameFridgeDoor, nil)
	leverLink := referenceframe.NewLinkInFrame(referenceframe.World,
		spatialmath.NewPoseFromPoint(r3.Vector{Y: 300}), frameHotWaterHinge, nil)
	fsSvc := inject.NewFrameSystemService("fs")
	fsSvc.FrameSystemConfigFunc = func(context.Context) (*framesystem.Config, error) {
		return &framesystem.Config{Parts: []*referenceframe.FrameSystemPart{
			{FrameConfig: doorLink}, {FrameConfig: leverLink},
		}}, nil
	}
	s.fsSvc = fsSvc
	if err := s.rebuildScene(context.Background(), 90, 35, false); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRebuildsKeepTheDoorAndLeverAngles(t *testing.T) {
	rebuilds := map[string]func(s *beanjaminCoffee) error{
		"refreshFrameSystemIfClean": func(s *beanjaminCoffee) error { return s.refreshFrameSystemIfClean(context.Background()) },
		"resetFrameSystem":          func(s *beanjaminCoffee) error { return s.resetFrameSystem(context.Background()) },
	}
	for name, rebuild := range rebuilds {
		t.Run(name, func(t *testing.T) {
			s := coffeeWithDoorAndLeverOpen(t)
			if err := rebuild(s); err != nil {
				t.Fatal(err)
			}
			if got := s.scene().doorOpenDegs; got != 90 {
				t.Errorf("doorOpenDegs = %v after %s, want 90", got, name)
			}
			if got := s.scene().hotWaterOpenDegs; got != 35 {
				t.Errorf("hotWaterOpenDegs = %v after %s, want 35", got, name)
			}
		})
	}
}

func TestOnlyOperatorCommandsClearTheDoorAndLeverAngles(t *testing.T) {
	for name, clear := range map[string]func(s *beanjaminCoffee) error{
		"proceed":     func(s *beanjaminCoffee) error { _, err := s.proceedQueue(context.Background()); return err },
		"reset_world": func(s *beanjaminCoffee) error { _, err := s.resetWorld(context.Background()); return err },
	} {
		t.Run(name, func(t *testing.T) {
			s := coffeeWithDoorAndLeverOpen(t)
			if err := clear(s); err != nil {
				t.Fatal(err)
			}
			if sc := s.scene(); sc.doorOpenDegs != 0 || sc.hotWaterOpenDegs != 0 {
				t.Errorf("after %s door=%v lever=%v, want both cleared", name, sc.doorOpenDegs, sc.hotWaterOpenDegs)
			}
		})
	}
}
