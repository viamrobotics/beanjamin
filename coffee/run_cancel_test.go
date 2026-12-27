package coffee

import (
	"context"
	"testing"
	"time"

	"go.viam.com/rdk/testutils/inject"
)

func blockingGripper() *inject.Gripper {
	g := inject.NewGripper("g")
	g.OpenFunc = func(ctx context.Context, _ map[string]any) error {
		<-ctx.Done()
		return ctx.Err()
	}
	g.GrabFunc = func(ctx context.Context, _ map[string]any) (bool, error) {
		<-ctx.Done()
		return false, ctx.Err()
	}
	return g
}

func TestDirectRunGripperCallsStopOnOperatorCancel(t *testing.T) {
	cases := map[string]func(s *beanjaminCoffee, ctx context.Context) error{
		"openGripper":  func(s *beanjaminCoffee, ctx context.Context) error { return s.openGripper(ctx) },
		"closeGripper": func(s *beanjaminCoffee, ctx context.Context) error { return s.closeGripper(ctx) },
		"openAndVerifyOpen": func(s *beanjaminCoffee, ctx context.Context) error {
			return s.openAndVerifyOpen(ctx, "let go of the cup")
		},
		"grabAndVerifyHolding": func(s *beanjaminCoffee, ctx context.Context) error { return s.grabAndVerifyHolding(ctx, "cup") },
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			s, _ := newTestCoffee(t, nil)
			s.gripper = blockingGripper()
			cancelCtx, cancel := context.WithCancel(context.Background())
			end := s.startDirectRun(context.Background(), cancelCtx, "troubleshoot")
			defer end()

			done := make(chan error, 1)
			go func() { done <- call(s, context.Background()) }()
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("got nil error from a cancelled gripper call")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("gripper call ignored the run's cancel")
			}
		})
	}
}
