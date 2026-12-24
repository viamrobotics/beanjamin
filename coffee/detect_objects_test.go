package coffee

import (
	"context"
	"errors"
	"testing"

	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/testutils/inject"
	viz "go.viam.com/rdk/vision"
)

var errStaleFrame = errors.New("no recent color frame: check USB connection")

func visionFailingFirst(failures int, calls *int) *inject.VisionService {
	svc := inject.NewVisionService("cup-vision")
	svc.GetObjectPointCloudsFunc = func(context.Context, string, map[string]any) ([]*viz.Object, error) {
		*calls++
		if *calls <= failures {
			return nil, errStaleFrame
		}
		return []*viz.Object{{}}, nil
	}
	return svc
}

func TestDetectObjectsRetriesCameraErrors(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failures  int
		wantErr   bool
		wantCalls int
	}{
		{name: "first attempt succeeds", failures: 0, wantCalls: 1},
		{name: "recovers on the last attempt", failures: detectAttempts - 1, wantCalls: detectAttempts},
		{name: "gives up after every attempt fails", failures: detectAttempts, wantErr: true, wantCalls: detectAttempts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			objects, err := (&beanjaminCoffee{}).detectObjects(context.Background(), visionFailingFirst(tc.failures, &calls), logging.NewTestLogger(t))
			if calls != tc.wantCalls {
				t.Fatalf("calls = %d, want %d", calls, tc.wantCalls)
			}
			if tc.wantErr {
				if !errors.Is(err, errStaleFrame) {
					t.Fatalf("err = %v, want it to wrap %v", err, errStaleFrame)
				}
				return
			}
			if err != nil || len(objects) != 1 {
				t.Fatalf("got %d objects, err %v; want 1 object, no error", len(objects), err)
			}
		})
	}
}

func TestDetectObjectsStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	svc := inject.NewVisionService("cup-vision")
	svc.GetObjectPointCloudsFunc = func(context.Context, string, map[string]any) ([]*viz.Object, error) {
		calls++
		cancel()
		return nil, errStaleFrame
	}

	_, err := (&beanjaminCoffee{}).detectObjects(ctx, svc, logging.NewTestLogger(t))
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	if !errors.Is(err, context.Canceled) || !errors.Is(err, errStaleFrame) {
		t.Fatalf("err = %v, want both the camera error and context.Canceled", err)
	}
}
