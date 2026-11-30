package coffee

import (
	"context"
	"errors"
	"testing"

	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/testutils/inject"
)

func TestArmOnlyInputsReadsOnlyTheArm(t *testing.T) {
	fs := stagingFS(t, true)
	s := stagingService(t, fs)
	s.cfg.ArmName = "arm"
	want := []referenceframe.Input{0.1, 0.2, 0.3, 0.4, 0.5, 0.6}
	s.arm = &inject.Arm{CurrentInputsFunc: func(context.Context) ([]referenceframe.Input, error) {
		return want, nil
	}}
	fsSvc := inject.NewFrameSystemService("fs")
	machineWideCalled := false
	fsSvc.CurrentInputsFunc = func(context.Context) (referenceframe.FrameSystemInputs, error) {
		machineWideCalled = true
		return nil, errors.New("gripper: GetCurrentInputs unimplemented")
	}
	s.fsSvc = fsSvc

	gotFS, inputs, err := s.armOnlyInputs(context.Background())
	if err != nil {
		t.Fatalf("armOnlyInputs: %v", err)
	}
	if machineWideCalled {
		t.Error("armOnlyInputs asked the frame system service for every component's inputs; one failing gripper or arm on the machine would fail every plan")
	}
	if gotFS != s.scene().fs {
		t.Error("armOnlyInputs must return the scene's frame system, which carries our held-item and staged frames")
	}
	got := inputs["arm"]
	if len(got) != len(want) {
		t.Fatalf("arm inputs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("arm inputs = %v, want %v", got, want)
		}
	}
}
