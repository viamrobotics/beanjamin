package coffee

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"beanjamin/coffee/order"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/robot/framesystem"
	"go.viam.com/rdk/spatialmath"
	"go.viam.com/rdk/testutils/inject"
)

func TestCancelStopsAndNothingElse(t *testing.T) {
	s, speech := newTestCoffee(t, nil)

	var stops atomic.Int32
	a := inject.NewArm("arm")
	a.StopFunc = func(context.Context, map[string]any) error {
		stops.Add(1)
		return nil
	}
	s.arm = a

	s.portafilterInMachine.Store(true)
	s.portafilterHasGrounds.Store(true)
	s.setStep(stepBrewing)
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	mustClaim(t, s, "test sequence")

	seqCtx := s.lease.cancelCtx
	go func() {
		<-seqCtx.Done()
		s.lease.release()
	}()

	resp, err := s.cancel(context.Background())
	if err != nil {
		t.Fatalf("cancel error: %v", err)
	}

	if resp["cancelled"] != true || resp["queue"] != "paused" {
		t.Errorf("resp = %v, want cancelled=true queue=paused", resp)
	}
	if got := stops.Load(); got != 1 {
		t.Errorf("arm.Stop called %d times, want 1", got)
	}
	if !s.lease.isPaused() {
		t.Error("queue should be paused after cancel")
	}
	if !s.portafilterInMachine.Load() || !s.portafilterHasGrounds.Load() {
		t.Error("cancel must not clear the portafilter state flags — a later fault log reads them")
	}
	if said := speech.calls(); len(said) != 1 || said[0] != cancelAnnouncement {
		t.Errorf("speech = %v, want one cancelAnnouncement", said)
	}
	if step, _ := s.currentStep.Load().(string); step != "" {
		t.Errorf("current_step = %q, want cleared", step)
	}
}

func TestCloseStopsTheArmAndWaitsForTheHolder(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	s.queueStop = make(chan struct{})
	s.iceBoard = nil

	var stops atomic.Int32
	a := inject.NewArm("arm")
	a.StopFunc = func(context.Context, map[string]any) error {
		stops.Add(1)
		return nil
	}
	s.arm = a

	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	mustClaim(t, s, "order queue")
	seqCtx := s.lease.cancelCtx
	var released atomic.Bool
	go func() {
		<-seqCtx.Done()
		time.Sleep(20 * time.Millisecond)
		released.Store(true)
		s.lease.release()
	}()

	if err := s.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := stops.Load(); got != 1 {
		t.Errorf("arm.Stop called %d times, want 1", got)
	}
	if !released.Load() {
		t.Error("Close returned before the holder released the arm")
	}
	if err := s.Close(context.Background()); err != nil {
		t.Errorf("second Close: %v, want a no-op", err)
	}
}

func TestCloseIdleLeavesTheArmAlone(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	s.queueStop = make(chan struct{})
	s.iceBoard = nil
	a := inject.NewArm("arm")
	a.StopFunc = func(context.Context, map[string]any) error {
		t.Error("Close must not stop the arm when nothing holds it")
		return nil
	}
	s.arm = a
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())

	if err := s.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestCancelIdlePausesSilently(t *testing.T) {
	s, speech := newTestCoffee(t, nil)

	a := inject.NewArm("arm")
	a.StopFunc = func(context.Context, map[string]any) error {
		t.Error("cancel must not stop the arm when nothing is running")
		return nil
	}
	s.arm = a
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())

	resp, err := s.cancel(context.Background())
	if err != nil {
		t.Fatalf("cancel error: %v", err)
	}
	if resp["cancelled"] != false || resp["queue"] != "paused" {
		t.Errorf("resp = %v, want cancelled=false queue=paused", resp)
	}
	if !s.lease.isPaused() {
		t.Error("an idle cancel must pause the queue")
	}
	if said := speech.calls(); len(said) != 0 {
		t.Errorf("speech = %v, want silence", said)
	}
}

func coffeeWithDirtyWorld(t *testing.T, cfgErr error) (*beanjaminCoffee, *referenceframe.FrameSystem, *int) {
	t.Helper()
	s, _ := newTestCoffee(t, nil)

	rebuilds := 0
	fsSvc := inject.NewFrameSystemService("fs")
	fsSvc.FrameSystemConfigFunc = func(context.Context) (*framesystem.Config, error) {
		rebuilds++
		if cfgErr != nil {
			return nil, cfgErr
		}
		return &framesystem.Config{}, nil
	}
	s.fsSvc = fsSvc

	dirty := referenceframe.NewEmptyFrameSystem("dirty")
	s.scene().fs = dirty
	s.scene().heldItemAttached = true
	s.scene().filterFrameLocked = true
	s.scene().stagedGlassPlaced = true

	return s, dirty, &rebuilds
}

func pausedCoffeeWithDirtyWorld(t *testing.T, cfgErr error) (*beanjaminCoffee, *referenceframe.FrameSystem, *int) {
	t.Helper()
	s, dirty, rebuilds := coffeeWithDirtyWorld(t, cfgErr)
	s.lease.pause()
	return s, dirty, rebuilds
}

func TestProceedRebuildsFrameSystemWhenPaused(t *testing.T) {
	s, dirty, rebuilds := pausedCoffeeWithDirtyWorld(t, nil)

	resp, err := s.proceedQueue(context.Background())
	if err != nil {
		t.Fatalf("proceed error: %v", err)
	}
	if resp["status"] != "resumed" || resp["frame_system_reset"] != true {
		t.Errorf("resp = %v, want status=resumed frame_system_reset=true", resp)
	}
	if *rebuilds != 1 {
		t.Errorf("frame system rebuilt %d times, want 1", *rebuilds)
	}
	if s.scene().fs == dirty {
		t.Error("the scene's frame system should have been replaced by the rebuild")
	}
	if s.scene().heldItemAttached || s.scene().filterFrameLocked || s.scene().stagedGlassPlaced {
		t.Errorf("rebuild must clear the mutation flags: held=%v locked=%v staged=%v",
			s.scene().heldItemAttached, s.scene().filterFrameLocked, s.scene().stagedGlassPlaced)
	}
	if s.lease.busy() {
		t.Error("proceed must hand the arm back after rebuilding")
	}
	if s.lease.isPaused() {
		t.Error("proceed should have lifted the pause")
	}
}

func TestProceedRebuildsFrameSystemWhenNotPaused(t *testing.T) {
	s, dirty, rebuilds := coffeeWithDirtyWorld(t, nil)

	resp, err := s.proceedQueue(context.Background())
	if err != nil {
		t.Fatalf("proceed error: %v", err)
	}
	if resp["frame_system_reset"] != true {
		t.Errorf("frame_system_reset = %v, want true even when the queue is not paused", resp["frame_system_reset"])
	}
	if resp["resumed"] != false {
		t.Errorf("resumed = %v, want false — there was no pause to release", resp["resumed"])
	}
	if *rebuilds != 1 {
		t.Errorf("frame system rebuilt %d times, want 1", *rebuilds)
	}
	if s.scene().fs == dirty {
		t.Error("the scene's frame system should have been replaced by the rebuild")
	}
	if s.scene().heldItemAttached || s.scene().filterFrameLocked || s.scene().stagedGlassPlaced {
		t.Errorf("rebuild must clear the mutation flags: held=%v locked=%v staged=%v",
			s.scene().heldItemAttached, s.scene().filterFrameLocked, s.scene().stagedGlassPlaced)
	}
}

func TestProceedTwiceResumesOnce(t *testing.T) {
	s, _, _ := pausedCoffeeWithDirtyWorld(t, nil)
	ctx := context.Background()

	first, err := s.proceedQueue(ctx)
	if err != nil {
		t.Fatalf("first proceed: unexpected error %v", err)
	}
	if first["resumed"] != true {
		t.Errorf("first proceed resumed = %v, want true", first["resumed"])
	}
	second, err := s.proceedQueue(ctx)
	if err != nil {
		t.Fatalf("second proceed: unexpected error %v", err)
	}
	if second["resumed"] != false {
		t.Errorf("second proceed resumed = %v, want false — the first one took the pause", second["resumed"])
	}
}

func TestProceedClearsThePauseItself(t *testing.T) {
	s, _, _ := pausedCoffeeWithDirtyWorld(t, nil)

	if _, err := s.proceedQueue(context.Background()); err != nil {
		t.Fatalf("proceed error: %v", err)
	}
	if s.lease.isPaused() {
		t.Error("proceed must clear the paused flag, not leave it for the queue goroutine")
	}
}

func TestCancelledManualActionPauseIsReleasable(t *testing.T) {
	s, _, _ := coffeeWithDirtyWorld(t, nil)
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())

	mustClaim(t, s, "test sequence")
	if !s.signalCancel() {
		t.Fatal("signalCancel should report the running sequence")
	}
	s.lease.release()

	resp, err := s.proceedQueue(context.Background())
	if err != nil {
		t.Fatalf("proceed error: %v", err)
	}
	if resp["resumed"] != true {
		t.Errorf("resumed = %v, want true — the cancel did pause the queue", resp["resumed"])
	}
	if s.lease.isPaused() {
		t.Error("the queue must not stay paused after proceed released it")
	}
}

func coffeeWithFridge(t *testing.T) (*beanjaminCoffee, spatialmath.Pose) {
	t.Helper()
	s, _, _ := coffeeWithDirtyWorld(t, nil)

	doorLink := referenceframe.NewLinkInFrame(referenceframe.World,
		spatialmath.NewPoseFromPoint(r3.Vector{X: 500}), frameFridgeDoor, nil)
	fsSvc := inject.NewFrameSystemService("fs")
	fsSvc.FrameSystemConfigFunc = func(context.Context) (*framesystem.Config, error) {
		return &framesystem.Config{Parts: []*referenceframe.FrameSystemPart{{FrameConfig: doorLink}}}, nil
	}
	s.fsSvc = fsSvc

	shut, err := framesystem.NewFromService(context.Background(), fsSvc, nil)
	if err != nil {
		t.Fatal(err)
	}
	base, err := doorBasePose(shut)
	if err != nil {
		t.Fatal(err)
	}
	return s, base
}

func doorOriginPose(t *testing.T, s *beanjaminCoffee) spatialmath.Pose {
	t.Helper()
	pose, err := doorBasePose(s.scene().fs)
	if err != nil {
		t.Fatal(err)
	}
	return pose
}

func TestProceedClearsTheFridgeDoorAngle(t *testing.T) {
	s, shut := coffeeWithFridge(t)
	s.scene().doorOpenDegs = 90

	resp, err := s.proceedQueue(context.Background())
	if err != nil {
		t.Fatalf("proceed error: %v", err)
	}
	if got, _ := resp["fridge_door_cleared_degs"].(float64); got != 90 {
		t.Errorf("fridge_door_cleared_degs = %v, want 90", resp["fridge_door_cleared_degs"])
	}
	if s.scene().doorOpenDegs != 0 {
		t.Errorf("doorOpenDegs = %v, want 0 — proceed asserts the door is shut", s.scene().doorOpenDegs)
	}
	if got := doorOriginPose(t, s); !spatialmath.PoseAlmostEqual(got, shut) {
		t.Errorf("rebuilt door origin at %v, want the authored shut transform %v", got, shut)
	}
}

func TestProceedRebuildFailureKeepsTheFridgeDoorAngle(t *testing.T) {
	s, _, _ := coffeeWithDirtyWorld(t, errors.New("boom"))
	s.scene().doorOpenDegs = 90

	if _, err := s.proceedQueue(context.Background()); err == nil {
		t.Fatal("proceed should fail when the frame system can't be rebuilt")
	}
	if s.scene().doorOpenDegs != 90 {
		t.Errorf("doorOpenDegs = %v, want 90 — a failed proceed must not forget the door", s.scene().doorOpenDegs)
	}
}

func TestProceedOmitsTheFridgeFieldWhenShut(t *testing.T) {
	s, _ := coffeeWithFridge(t)

	resp, err := s.proceedQueue(context.Background())
	if err != nil {
		t.Fatalf("proceed error: %v", err)
	}
	if _, ok := resp["fridge_door_cleared_degs"]; ok {
		t.Errorf("fridge_door_cleared_degs = %v, want the field omitted for a door already shut", resp["fridge_door_cleared_degs"])
	}
}

func TestProceedRefusesWhileASequenceRuns(t *testing.T) {
	s, dirty, rebuilds := pausedCoffeeWithDirtyWorld(t, nil)
	mustClaim(t, s, "test sequence")

	if _, err := s.proceedQueue(context.Background()); err == nil {
		t.Fatal("proceed should refuse while a sequence is still running")
	}
	if *rebuilds != 0 {
		t.Errorf("frame system rebuilt %d times, want 0", *rebuilds)
	}
	if s.scene().fs != dirty {
		t.Error("a refused proceed must leave the scene alone")
	}
	if !s.lease.isPaused() {
		t.Error("a refused proceed must not unpause the queue")
	}
}

func TestProceedRebuildFailureKeepsQueuePaused(t *testing.T) {
	s, _, _ := pausedCoffeeWithDirtyWorld(t, errors.New("boom"))

	if _, err := s.proceedQueue(context.Background()); err == nil {
		t.Fatal("proceed should fail when the frame system can't be rebuilt")
	}
	if s.lease.busy() {
		t.Error("a failed rebuild must still hand the arm back")
	}
	if !s.lease.isPaused() {
		t.Error("queue should still be paused after a failed rebuild")
	}
}

func TestResetWorldRefusesWhileASequenceHoldsTheArm(t *testing.T) {
	s, dirty, rebuilds := coffeeWithDirtyWorld(t, nil)
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	s.queue.Enqueue(order.Order{ID: "next", Drink: "espresso"})
	s.portafilterInMachine.Store(true)
	s.portafilterHasGrounds.Store(true)
	s.scene().doorOpenDegs = 90
	mustClaim(t, s, "test sequence")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := s.resetWorld(ctx); err == nil {
		t.Fatal("reset_world should fail while a sequence is still running")
	}
	if *rebuilds != 0 {
		t.Errorf("frame system rebuilt %d times, want 0", *rebuilds)
	}
	if s.scene().fs != dirty {
		t.Error("a refused reset_world must leave the scene alone")
	}
	if !s.scene().heldItemAttached || !s.scene().filterFrameLocked || !s.scene().stagedGlassPlaced {
		t.Errorf("a refused reset_world must keep the mutation flags: held=%v locked=%v staged=%v",
			s.scene().heldItemAttached, s.scene().filterFrameLocked, s.scene().stagedGlassPlaced)
	}
	if got := s.queue.Len(); got != 1 {
		t.Errorf("queue Len = %d, want 1 — a refused reset_world must not clear the queue", got)
	}
	if !s.portafilterInMachine.Load() || !s.portafilterHasGrounds.Load() {
		t.Error("a refused reset_world must keep the portafilter state flags")
	}
	if s.scene().doorOpenDegs != 90 {
		t.Errorf("doorOpenDegs = %v, want 90", s.scene().doorOpenDegs)
	}
	if !s.lease.busy() {
		t.Error("reset_world released a running gate it never claimed")
	}
}

func TestResetWorldHoldsTheGateWhileRebuilding(t *testing.T) {
	s, dirty, _ := coffeeWithDirtyWorld(t, nil)
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())
	mustClaim(t, s, "test sequence")
	seqCtx := s.lease.cancelCtx
	go func() {
		<-seqCtx.Done()
		s.lease.release()
	}()

	var claimedDuringRebuild, heldDuringRebuild bool
	fsSvc := inject.NewFrameSystemService("fs")
	fsSvc.FrameSystemConfigFunc = func(context.Context) (*framesystem.Config, error) {
		heldDuringRebuild = s.lease.busy()
		_, competeErr := s.lease.claimManual("competing sequence")
		claimedDuringRebuild = competeErr == nil
		return &framesystem.Config{}, nil
	}
	s.fsSvc = fsSvc

	resp, err := s.resetWorld(context.Background())
	if err != nil {
		t.Fatalf("reset_world error: %v", err)
	}
	if resp["cancelled"] != true || resp["unpaused"] != true {
		t.Errorf("resp = %v, want cancelled=true unpaused=true", resp)
	}
	if !heldDuringRebuild || claimedDuringRebuild {
		t.Errorf("rebuild ran with gate held=%v, competing claim succeeded=%v — want held and refused",
			heldDuringRebuild, claimedDuringRebuild)
	}
	if s.scene().fs == dirty {
		t.Error("the scene's frame system should have been replaced by the rebuild")
	}
	if s.lease.busy() {
		t.Error("reset_world must hand the arm back after rebuilding")
	}
}

func TestResetWorldReleasesTheGateOnRebuildFailure(t *testing.T) {
	s, _, _ := pausedCoffeeWithDirtyWorld(t, errors.New("boom"))
	s.lease.cancelCtx, s.lease.cancelFunc = context.WithCancel(context.Background())

	if _, err := s.resetWorld(context.Background()); err == nil {
		t.Fatal("reset_world should fail when the frame system can't be rebuilt")
	}
	if s.lease.busy() {
		t.Error("a failed reset_world must still hand the arm back")
	}
	if !s.lease.isPaused() {
		t.Error("queue should still be paused after a failed rebuild")
	}
}

func TestClearQueueKeepsInFlightOrder(t *testing.T) {
	ctx := context.Background()
	s := newStatusService(t, &Config{})
	s.queue.Enqueue(order.Order{ID: "current", Drink: "espresso", CustomerName: "Bob"})
	s.queue.Enqueue(order.Order{ID: "next", Drink: "lungo", CustomerName: "Cleo"})
	s.queue.Start()
	s.setStep(stepBrewing)

	res, err := s.DoCommand(ctx, map[string]any{"clear_queue": true})
	if err != nil {
		t.Fatalf("clear_queue error: %v", err)
	}
	if got, _ := res["removed"].(int); got != 1 {
		t.Errorf("removed = %v, want 1 (the backlog only)", res["removed"])
	}
	if kept, _ := res["kept_current"].(bool); !kept {
		t.Errorf("kept_current = %v, want true", res["kept_current"])
	}
	if got, _ := res["kept_current_order_id"].(string); got != "current" {
		t.Errorf("kept_current_order_id = %v, want %q", res["kept_current_order_id"], "current")
	}

	st, err := s.Status(ctx)
	if err != nil {
		t.Fatalf("get_queue error: %v", err)
	}
	orders, _ := st["orders"].([]any)
	if len(orders) != 1 {
		t.Fatalf("orders after clear_queue = %d, want 1 (the in-flight order stays visible)", len(orders))
	}
	order, _ := orders[0].(map[string]any)
	if order["id"] != "current" {
		t.Errorf("surviving order id = %v, want %q", order["id"], "current")
	}

	s.setStep(stepServing)
	if list := s.queue.List(); len(list) != 1 || list[0].ID != s.queue.CurrentID() || list[0].RawStep != stepServing {
		t.Errorf("queue after setStep = %+v, want only the in-flight order at raw_step %q", list, stepServing)
	}
}

func TestClearQueueOnIdleQueueClearsEverythingPending(t *testing.T) {
	s := newStatusService(t, &Config{})
	s.queue.Enqueue(order.Order{ID: "a", Drink: "espresso"})
	s.queue.Enqueue(order.Order{ID: "b", Drink: "espresso"})

	res, err := s.DoCommand(context.Background(), map[string]any{"clear_queue": true})
	if err != nil {
		t.Fatalf("clear_queue error: %v", err)
	}
	if got, _ := res["removed"].(int); got != 2 {
		t.Errorf("removed = %v, want 2", res["removed"])
	}
	if kept, _ := res["kept_current"].(bool); kept {
		t.Error("kept_current = true on an idle queue, want false")
	}
	if got := s.queue.Len(); got != 0 {
		t.Errorf("Len after clear_queue = %d, want 0", got)
	}
}

func TestRewindIsGone(t *testing.T) {
	for _, def := range coffeeCommands {
		if def.key == "rewind" {
			t.Fatal("rewind is still in the DoCommand dispatch table")
		}
	}
}
