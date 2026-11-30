package coffee

import (
	"context"
	"errors"
	"testing"

	"beanjamin/coffee/order"

	"go.viam.com/rdk/testutils/inject"
)

func faultingGripper() *inject.Gripper {
	g := inject.NewGripper("g")
	g.DoFunc = func(context.Context, map[string]any) (map[string]any, error) {
		return nil, errors.New("gripper unreachable")
	}
	return g
}

func TestFaultWithStrandedStatePausesQueue(t *testing.T) {
	s, _, _ := coffeeWithDirtyWorld(t, nil)
	s.portafilterInMachine.Store(true)
	s.gripper = faultingGripper()
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())

	if err := s.prepareDrink(context.Background(), s.lease.cancelCtx, order.NewOrder("espresso", "Alice", "", "")); err == nil {
		t.Fatal("prepareDrink should fail on the unreadable gripper")
	}
	if !s.lease.isPaused() {
		t.Error("a fault that stranded state must pause the queue")
	}
	if s.lease.busy() {
		t.Error("prepareDrink must not hold the arm itself — the queue claims it")
	}
}

func TestFaultWithCleanWorldPausesQueue(t *testing.T) {
	s, _, _ := coffeeWithDirtyWorld(t, nil)
	s.scene().heldItemAttached = false
	s.scene().filterFrameLocked = false
	s.scene().stagedGlassPlaced = false
	s.gripper = faultingGripper()
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())

	if err := s.prepareDrink(context.Background(), s.lease.cancelCtx, order.NewOrder("espresso", "Alice", "", "")); err == nil {
		t.Fatal("prepareDrink should fail on the unreadable gripper")
	}
	if !s.lease.isPaused() {
		t.Error("a fault must pause the queue even with no mid-cycle state recorded")
	}
}

func TestOperatorCancelLeavesPauseToCancel(t *testing.T) {
	s, _, _ := coffeeWithDirtyWorld(t, nil)
	s.portafilterHasGrounds.Store(true)
	s.gripper = faultingGripper()
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	s.lease.cancelFunc()

	if err := s.prepareDrink(context.Background(), s.lease.cancelCtx, order.NewOrder("espresso", "Alice", "", "")); err == nil {
		t.Fatal("prepareDrink should fail on the unreadable gripper")
	}
	if s.lease.isPaused() {
		t.Error("the fault path must leave an operator-cancelled order's pause to the cancel")
	}
}

func TestStrandedStateNamesEachFlag(t *testing.T) {
	cases := []struct {
		name  string
		setup func(s *beanjaminCoffee)
		want  string
	}{
		{name: "clean", setup: func(*beanjaminCoffee) {}},
		{name: "portafilter in machine", setup: func(s *beanjaminCoffee) { s.portafilterInMachine.Store(true) }, want: "portafilter in machine"},
		{name: "grounds in portafilter", setup: func(s *beanjaminCoffee) { s.portafilterHasGrounds.Store(true) }, want: "grounds in portafilter"},
		{name: "filter frame locked", setup: func(s *beanjaminCoffee) { s.scene().filterFrameLocked = true }, want: "filter frame locked"},
		{name: "item in gripper", setup: func(s *beanjaminCoffee) { s.scene().heldItemAttached = true }, want: "item in gripper"},
		{name: "glass staged", setup: func(s *beanjaminCoffee) { s.scene().stagedGlassPlaced = true }, want: "glass staged"},
		{name: "mug at hot water", setup: func(s *beanjaminCoffee) { s.scene().stagedMugPlaced = true }, want: "mug at the hot water dispenser"},
		{name: "fridge door open", setup: func(s *beanjaminCoffee) { s.scene().doorOpenDegs = 90 }, want: "fridge door open 90°"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newTestCoffee(t, nil)
			tc.setup(s)
			got := s.strandedState()
			if tc.want == "" {
				if len(got) != 0 {
					t.Errorf("strandedState() = %v, want none", got)
				}
				return
			}
			if len(got) != 1 || got[0] != tc.want {
				t.Errorf("strandedState() = %v, want [%s]", got, tc.want)
			}
		})
	}
}
