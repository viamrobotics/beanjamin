package coffee

import (
	"context"
	"testing"
	"time"

	"go.viam.com/rdk/resource"
	"go.viam.com/rdk/testutils/inject"

	"beanjamin/coffee/order"
	"beanjamin/coffee/speech"
)

// hungService answers nothing until its caller gives up.
type hungService struct {
	resource.AlwaysRebuild
	called chan struct{}
}

func (h *hungService) Name() resource.Name { return resource.Name{} }
func (h *hungService) DoCommand(ctx context.Context, _ map[string]any) (map[string]any, error) {
	select {
	case h.called <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}
func (h *hungService) Close(context.Context) error                    { return nil }
func (h *hungService) Status(context.Context) (map[string]any, error) { return nil, nil }

func TestCancelFreesTheArmFromAHungSpeechService(t *testing.T) {
	hung := &hungService{called: make(chan struct{}, 1)}
	say := map[string]func(s *beanjaminCoffee, cancelCtx context.Context){
		"greeting": func(s *beanjaminCoffee, cancelCtx context.Context) {
			o := order.NewOrder("espresso", "Alice", "Hello Alice", "")
			if got := s.safeExecuteOrder(cancelCtx, o); got != order.OutcomeCancelled {
				t.Errorf("outcome = %q, want %q", got, order.OutcomeCancelled)
			}
		},
		"mid-order line": func(s *beanjaminCoffee, cancelCtx context.Context) {
			end := s.startRun(context.Background(), cancelCtx, "order", true)
			s.handOffCall(func(ctx context.Context) { _ = s.speaker.SayAlways(ctx, "almost ready") })
			_ = end()
		},
	}
	for name, run := range say {
		t.Run(name, func(t *testing.T) {
			s, _, _ := coffeeWithDirtyWorld(t, nil)
			freshLease(s)
			s.gripper = faultingGripper()
			s.speaker = speech.NewSpeaker(hung, true)
			cancelCtx, err := s.lease.claimAutomated("order queue")
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				run(s, cancelCtx)
				s.lease.release()
			}()
			<-hung.called

			s.signalCancel()
			if err := s.waitForIdle(context.Background(), time.Second); err != nil {
				t.Errorf("the arm is still held after a cancel: %v", err)
			}
		})
	}
}

func TestSideCallsHaveADeadline(t *testing.T) {
	limited := func(ctx context.Context) {
		t.Helper()
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > sideCallTimeout {
			t.Errorf("deadline = %v (set: %v), want one within %s", deadline, ok, sideCallTimeout)
		}
	}
	calls := 0
	sen := inject.NewSensor("usage")
	sen.ReadingsFunc = func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		calls++
		limited(ctx)
		return map[string]any{}, nil
	}
	do := func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		calls++
		limited(ctx)
		return nil, nil
	}
	sen.DoFunc = do
	svc := inject.NewGenericService("svc")
	svc.DoFunc = do

	s, _ := newTestCoffee(t, nil)
	s.customerDetector, s.crm = svc, svc
	o := order.NewOrder("espresso", "Alice", "", "")
	o.CustomerEmail = "alice@example.com"
	ctx := context.Background()
	s.incrementSensorReading(ctx, sen, "water", "water_used", 1)
	s.recordOrderHistory(ctx, o)
	s.creditLoyaltyPoint(ctx, o)
	if calls != 4 {
		t.Errorf("%d calls made, want 4", calls)
	}
}
