package coffee

import (
	"context"
	"errors"
	"testing"

	"go.viam.com/rdk/testutils/inject"

	"beanjamin/coffee/order"
)

type capturingSink struct{ readings []order.Reading }

func (c *capturingSink) PushOrderReading(r order.Reading) { c.readings = append(c.readings, r) }

func TestFailedOrderReadingNamesTheRunningStep(t *testing.T) {
	s, _, _ := coffeeWithDirtyWorld(t, nil)
	freshLease(s)
	sink := &capturingSink{}
	s.orderSensorSink = sink
	g := inject.NewGripper("g")
	g.DoFunc = func(context.Context, map[string]any) (map[string]any, error) {
		s.currentStep.Store(stepGrinding)
		return nil, errors.New("gripper driver unreachable")
	}
	s.gripper = g

	cancelCtx, err := s.lease.claimAutomated("order queue")
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	s.safeExecuteOrder(cancelCtx, order.NewOrder("espresso", "Alice", "", ""))
	s.lease.release()

	if len(sink.readings) != 1 {
		t.Fatalf("got %d readings, want 1", len(sink.readings))
	}
	r := sink.readings[0]
	if r.ExecErr == nil {
		t.Fatal("reading has no error, want the gripper failure")
	}
	if r.FailedStep != stepGrinding {
		t.Errorf("FailedStep = %q, want %q", r.FailedStep, stepGrinding)
	}
}
