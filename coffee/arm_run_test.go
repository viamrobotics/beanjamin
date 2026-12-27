package coffee

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/testutils/inject"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func runCoffee(t *testing.T) (*beanjaminCoffee, func() error) {
	t.Helper()
	s, _ := newTestCoffee(t, nil)
	end := s.startRun(context.Background(), context.Background(), "order", true)
	t.Cleanup(func() { _ = end() })
	return s, end
}

func failingGripper(err error) *inject.Gripper {
	g := inject.NewGripper("g")
	g.OpenFunc = func(context.Context, map[string]any) error { return err }
	return g
}

type recorder struct {
	mu  sync.Mutex
	ran []string
}

func (r *recorder) move(name string) move {
	return move{name: name, bookkeep: func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.ran = append(r.ran, name)
	}}
}

func (r *recorder) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ran)
}

func blocking(release chan struct{}) move {
	return move{bookkeep: func() { <-release }}
}

func TestHandOffRunsNowWithoutARun(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	var r recorder
	if err := s.handOff(context.Background(), r.move("a")); err != nil {
		t.Fatal(err)
	}
	if got := r.got(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("ran %v, want a to run immediately", got)
	}
}

func TestHandOffDoesNotWaitAndRunsInOrder(t *testing.T) {
	s, _ := runCoffee(t)
	var r recorder
	release := make(chan struct{})
	ctx := context.Background()

	if err := s.handOff(ctx, blocking(release)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b"} {
		if err := s.handOff(ctx, r.move(name)); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.got(); len(got) != 0 {
		t.Fatalf("ran %v before the blocking move finished", got)
	}
	close(release)
	if err := s.settle(); err != nil {
		t.Fatal(err)
	}
	if got := r.got(); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("ran %v, want a then b", got)
	}
}

func TestFailureSkipsTheRest(t *testing.T) {
	s, _ := runCoffee(t)
	boom := errors.New("gripper faulted")
	s.gripper = failingGripper(boom)
	var r recorder
	ctx := context.Background()

	_ = s.openGripper(ctx)
	_ = s.handOff(ctx, r.move("b"))
	if err := s.settle(); !errors.Is(err, boom) {
		t.Fatalf("settle err = %v, want the gripper failure", err)
	}
	if got := r.got(); len(got) != 0 {
		t.Errorf("ran %v after the failure", got)
	}
	if err := s.handOff(ctx, r.move("c")); !errors.Is(err, boom) {
		t.Errorf("handOff after a failure = %v, want the failure", err)
	}
	if got := r.got(); len(got) != 0 {
		t.Error("a move ran after the order failed")
	}
}

func TestExecutionPanicFailsTheOrder(t *testing.T) {
	s, _ := runCoffee(t)
	var r recorder
	ctx := context.Background()
	_ = s.handOff(ctx, move{name: "boom", bookkeep: func() { panic("boom") }})
	_ = s.handOff(ctx, r.move("b"))
	if err := s.settle(); err == nil {
		t.Fatal("settle err = nil, want the panic as an error")
	}
	if got := r.got(); len(got) != 0 {
		t.Errorf("ran %v after the panic", got)
	}
}

func TestRunMoveOrder(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	var order []string
	g := inject.NewGripper("g")
	g.OpenFunc = func(context.Context, map[string]any) error { order = append(order, "gripper"); return nil }
	s.gripper = g

	m := move{bookkeep: func() { order = append(order, "bookkeep") }, gripper: openGripperAction, sleep: time.Millisecond}
	if err := s.runMove(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(order, []string{"bookkeep", "gripper"}) {
		t.Errorf("ran %v, want bookkeep then gripper", order)
	}
}

func TestSetStepFollowsTheArm(t *testing.T) {
	s, _ := runCoffee(t)
	s.setStepNow(stepTamping)
	release := make(chan struct{})
	_ = s.handOff(context.Background(), blocking(release))

	s.setStep(stepLockingPortafilter)
	if got, _ := s.currentStep.Load().(string); got != stepTamping {
		t.Errorf("step = %q while the arm is still moving, want %q", got, stepTamping)
	}
	close(release)
	if err := s.settle(); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.currentStep.Load().(string); got != stepLockingPortafilter {
		t.Errorf("step = %q after the move, want %q", got, stepLockingPortafilter)
	}
}

func TestSyncRegionRunsNow(t *testing.T) {
	s, _ := runCoffee(t)
	var r recorder
	release, err := s.syncRegion()
	if err != nil {
		t.Fatal(err)
	}
	_ = s.handOff(context.Background(), r.move("a"))
	if got := r.got(); !slices.Equal(got, []string{"a"}) {
		t.Errorf("ran %v, want a to run immediately inside the region", got)
	}
	release()
	if s.aheadRun() == nil {
		t.Error("the run should plan ahead again after the region")
	}
}

func TestEndRunReportsAQueuedFailure(t *testing.T) {
	s, end := runCoffee(t)
	boom := errors.New("gripper faulted")
	s.gripper = failingGripper(boom)
	_ = s.openGripper(context.Background())
	if err := end(); !errors.Is(err, boom) {
		t.Fatalf("end = %v, want the queued failure", err)
	}
	if s.run != nil {
		t.Error("end should clear the run")
	}
}

func TestAwayFromStart(t *testing.T) {
	start := []referenceframe.Input{0, 1, 2}
	for _, tc := range []struct {
		name string
		now  []referenceframe.Input
		want string
	}{
		{name: "within tolerance", now: []referenceframe.Input{0.005, 1, 1.995}},
		{name: "two joints off", now: []referenceframe.Input{0.05, 1, 1.9}, want: "joint 1 is +2.9° off, joint 3 is -5.7° off"},
		{name: "joint count differs", now: []referenceframe.Input{0, 1}, want: "arm reports 2 joints, the plan starts with 3"},
	} {
		t.Run(tc.name, func(t *testing.T) { requireErrSaying(t, awayFromStart(tc.now, start), tc.want) })
	}
}

func TestStoppedFromOutside(t *testing.T) {
	live := context.Background()
	cancelled, cancel := context.WithCancel(live)
	cancel()
	stopped := status.Error(codes.Canceled, "context canceled")
	for _, tc := range []struct {
		name        string
		ctx         context.Context
		err         error
		wantOutside bool
	}{
		{name: "the run was not cancelled", ctx: live, err: fmt.Errorf("revolution 6: %w", stopped), wantOutside: true},
		{name: "the run was cancelled", ctx: cancelled, err: stopped},
		{name: "another failure", ctx: live, err: status.Error(codes.Unknown, "servo error")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := stoppedFromOutside(tc.ctx, tc.err)
			if !errors.Is(got, tc.err) {
				t.Errorf("stoppedFromOutside = %v, want it to wrap %v", got, tc.err)
			}
			if outside := strings.Contains(got.Error(), "outside this run"); outside != tc.wantOutside {
				t.Errorf("stoppedFromOutside = %v, want outside = %v", got, tc.wantOutside)
			}
		})
	}
}

func requireErrSaying(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to say %q", err, want)
	}
}

func TestExecutionCauseDropsThePlannersLaterContext(t *testing.T) {
	s, _ := runCoffee(t)
	cause := errors.New("close gripper: not connected")
	ctx := context.Background()

	_ = s.handOff(ctx, move{name: "grab", run: func(context.Context) error { return cause }})
	err := s.settle()
	planned := fmt.Errorf("place_in_dirty-container-area: open gripper to release cup: %w", err)

	if got := executionCause(planned); got != cause {
		t.Errorf("executionCause = %v, want the execution failure alone", got)
	}
	planning := errors.New("motion planning failed")
	if got := executionCause(planning); got != planning {
		t.Errorf("executionCause changed a planner-side error: %v", got)
	}
}
