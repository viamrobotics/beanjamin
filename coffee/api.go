package coffee

import (
	"context"
	"fmt"
	"slices"
	"time"

	"go.viam.com/rdk/module/trace"
)

func (s *beanjaminCoffee) Status(ctx context.Context) (map[string]any, error) {
	_, span := trace.StartSpan(ctx, "beanjamin::Status")
	defer span.End()
	orders := s.queue.List()

	currentID := s.queue.CurrentID()
	// structpb.NewStruct (used by RDK to serialize Status over the wire) only
	// accepts []any for list values, not []map[string]any, so
	// the slice element type must be any.
	orderMaps := make([]any, len(orders))
	for i, o := range orders {
		history := make([]any, len(o.StepHistory))
		for j, e := range o.StepHistory {
			history[j] = map[string]any{
				"step":       e.Step,
				"started_at": e.StartedAt.Format(time.RFC3339),
			}
		}
		completedAt := ""
		if !o.CompletedAt.IsZero() {
			completedAt = o.CompletedAt.Format(time.RFC3339)
		}
		orderMaps[i] = map[string]any{
			"id":                     o.ID,
			"drink":                  o.WireDrink(),
			"beans":                  o.Beans,
			"customer_name":          o.CustomerName,
			"modified_customer_name": o.ModifiedCustomerName,
			"fulfillment":            o.Fulfillment,
			"milk":                   o.Milk,
			"spice":                  o.Spice,
			"enqueued_at":            o.EnqueuedAt.Format(time.RFC3339),
			"raw_step":               o.RawStep,
			"step_history":           history,
			"completed_at":           completedAt,
			"cancellable":            o.CompletedAt.IsZero() && o.ID != currentID,
		}
	}
	step, _ := s.currentStep.Load().(string)
	resp := map[string]any{
		// count reports pending depth only — orders waiting to be made.
		// Recently-completed orders are visible in `orders` but don't add
		// to depth. Returned as float64 so in-process callers see the
		// same type as gRPC callers (structpb forces all numbers to
		// double on the wire).
		"count":        float64(s.queue.Len()),
		"orders":       orderMaps,
		"is_paused":    s.lease.isPaused(),
		"is_busy":      s.lease.busy(),
		"arm_holder":   s.lease.holderName(),
		"current_step": step,
		// The beans an order may name, regular first, for a client to offer.
		"bean_options": stringsToAny(s.menu().BeanOptions()),
		// Kept for clients that predate bean_options.
		"can_serve_decaf":         slices.Contains(s.menu().Beans, "decaf"),
		"fault_active":            s.faultAlarm.Active(),
		"accept_delivery":         s.deliveryAccepting(),
		"mug_drinks_available":    s.cfg.CanServeMugDrinks,
		"hot_chocolate_available": s.cfg.CanServeHotChocolate,
		"iced_available":          s.cfg.CanServeIced,
		// Whether report_issue is wired to a sensor, for the kiosk to offer it.
		"issue_reports_available": s.issueSink != nil,
	}
	if s.cfg.CanServeIcedLatte {
		milkOptions := make([]any, len(s.cfg.MilkOptions))
		for i, m := range s.cfg.MilkOptions {
			milkOptions[i] = m.Name
		}
		resp["milk_options"] = milkOptions
	}
	if wait, ok := s.drinkDurations.expectedWait(orders, currentID, time.Now()); ok {
		resp["expected_wait_sec"] = wait.Round(time.Second).Seconds()
	}
	if len(s.cfg.SpiceOptions) > 0 {
		resp["spice_options"] = stringsToAny(s.cfg.spiceNames())
	}
	s.logger.Debugw("Status", "response", resp)
	return resp, nil
}

func parseCupFlowCount(v any) (int, error) {
	count := 1
	switch n := v.(type) {
	case bool:
	case float64:
		count = int(n)
	default:
		return 0, fmt.Errorf("run_cup_flow must be an iteration count (number) or true, got %T", v)
	}
	if count < 1 {
		return 0, fmt.Errorf("run_cup_flow count must be >= 1, got %d", count)
	}
	return count, nil
}

func parseOptionalBool(cmd map[string]any, key string) (bool, error) {
	v, ok := cmd[key]
	if !ok {
		return false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("%s must be a boolean, got %T", key, v)
	}
	return b, nil
}

func parseActionOptions(cmd map[string]any) (actionOptions, error) {
	var opts actionOptions
	var err error
	if opts.withGlass, err = parseOptionalBool(cmd, "with_glass"); err != nil {
		return opts, err
	}
	if opts.planOnly, err = parseOptionalBool(cmd, "plan_only"); err != nil {
		return opts, err
	}
	if v, ok := cmd["ice_dwell_sec"]; ok {
		sec, isNum := v.(float64)
		if !isNum || sec <= 0 {
			return opts, fmt.Errorf("ice_dwell_sec must be a positive number of seconds, got %v", v)
		}
		opts.iceDwell = secondsToDuration(sec)
	}
	return opts, nil
}

type commandDef struct {
	key      string
	needsStr bool
	spanName func(cmd map[string]any) string
	run      func(s *beanjaminCoffee, ctx context.Context, cmd map[string]any) (map[string]any, error)
}

func (d commandDef) matches(cmd map[string]any) bool {
	v, ok := cmd[d.key]
	if !ok {
		return false
	}
	if d.needsStr {
		_, isStr := v.(string)
		return isStr
	}
	return true
}

var coffeeCommands = []commandDef{
	{key: "prepare_order", run: func(s *beanjaminCoffee, ctx context.Context, cmd map[string]any) (map[string]any, error) {
		return s.enqueueOrder(ctx, cmd["prepare_order"])
	}},
	{key: "execute_action", needsStr: true,
		spanName: func(cmd map[string]any) string {
			return "execute_action[" + cmd["execute_action"].(string) + "]"
		},
		run: func(s *beanjaminCoffee, ctx context.Context, cmd map[string]any) (map[string]any, error) {
			opts, err := parseActionOptions(cmd)
			if err != nil {
				return nil, err
			}
			return s.executeAction(ctx, cmd["execute_action"].(string), opts)
		}},
	{key: "cancel", run: func(s *beanjaminCoffee, ctx context.Context, _ map[string]any) (map[string]any, error) {
		return s.cancel(ctx)
	}},
	{key: "cancel_order", run: func(s *beanjaminCoffee, ctx context.Context, cmd map[string]any) (map[string]any, error) {
		return s.cancelOrder(ctx, cmd["cancel_order"])
	}},
	{key: "report_issue", run: func(s *beanjaminCoffee, _ context.Context, cmd map[string]any) (map[string]any, error) {
		return s.reportIssue(cmd["report_issue"])
	}},
	{key: "get_queue", run: func(s *beanjaminCoffee, ctx context.Context, _ map[string]any) (map[string]any, error) {
		return s.Status(ctx)
	}},
	{key: "proceed", run: func(s *beanjaminCoffee, ctx context.Context, _ map[string]any) (map[string]any, error) {
		return s.proceedQueue(ctx)
	}},
	{key: "clear_queue", run: func(s *beanjaminCoffee, _ context.Context, _ map[string]any) (map[string]any, error) {
		return s.clearQueue()
	}},
	{key: "cleanup_pending_clips", run: func(s *beanjaminCoffee, _ context.Context, _ map[string]any) (map[string]any, error) {
		return s.clips.CleanupPendingClips()
	}},
	{key: "reset_world", run: func(s *beanjaminCoffee, ctx context.Context, _ map[string]any) (map[string]any, error) {
		return s.resetWorld(ctx)
	}},
	{key: "delivery_machine_heartbeat", run: func(s *beanjaminCoffee, _ context.Context, cmd map[string]any) (map[string]any, error) {
		return s.deliveryMachineHeartbeat(cmd["delivery_machine_heartbeat"])
	}},
	{key: "delivery_pending", run: func(s *beanjaminCoffee, _ context.Context, _ map[string]any) (map[string]any, error) {
		return s.deliveryPending()
	}},
	{key: "delivery_machine_ready", run: func(s *beanjaminCoffee, _ context.Context, _ map[string]any) (map[string]any, error) {
		return s.deliveryMachineReady()
	}},
	{key: "delivery_handover_status", run: func(s *beanjaminCoffee, _ context.Context, cmd map[string]any) (map[string]any, error) {
		return s.deliveryHandoverStatus(cmd["delivery_handover_status"])
	}},
	{key: "detect_delivery_slot", run: func(s *beanjaminCoffee, ctx context.Context, _ map[string]any) (map[string]any, error) {
		return s.detectDeliverySlotCommand(ctx)
	}},
	{key: "place_in_delivery_cart", run: func(s *beanjaminCoffee, ctx context.Context, cmd map[string]any) (map[string]any, error) {
		return s.placeInDeliveryCartCommand(ctx, cmd["place_in_delivery_cart"])
	}},
	{key: "send_daily_summary", run: func(s *beanjaminCoffee, ctx context.Context, _ map[string]any) (map[string]any, error) {
		return s.sendDailySummary(ctx)
	}},
	{key: "run_cup_flow", run: func(s *beanjaminCoffee, ctx context.Context, cmd map[string]any) (map[string]any, error) {
		count, err := parseCupFlowCount(cmd["run_cup_flow"])
		if err != nil {
			return nil, err
		}
		return s.runCupFlow(ctx, count)
	}},
	// Stream deck key commands.
	{key: "action", needsStr: true,
		spanName: func(cmd map[string]any) string { return "action[" + cmd["action"].(string) + "]" },
		run: func(s *beanjaminCoffee, ctx context.Context, cmd map[string]any) (map[string]any, error) {
			switch action := cmd["action"].(string); action {
			case "open_gripper":
				return s.handleOpenGripper(ctx)
			case "close_gripper":
				return s.handleCloseGripper(ctx)
			default:
				return nil, fmt.Errorf("unknown action %q", action)
			}
		}},
}

func (s *beanjaminCoffee) DoCommand(ctx context.Context, cmd map[string]any) (map[string]any, error) {
	ctx, span := trace.StartSpan(ctx, "beanjamin::DoCommand")
	defer span.End()

	for _, def := range coffeeCommands {
		if def.matches(cmd) {
			return s.runCommand(ctx, def, cmd)
		}
	}

	err := fmt.Errorf("unknown command, supported commands: cancel, cancel_order, prepare_order, execute_action, get_queue, proceed, clear_queue, cleanup_pending_clips, reset_world, run_cup_flow, action, delivery_machine_heartbeat, delivery_pending, delivery_machine_ready, delivery_handover_status, detect_delivery_slot, place_in_delivery_cart, send_daily_summary")
	s.logger.Warnw("DoCommand", "error", err)
	return nil, err
}

func (s *beanjaminCoffee) runCommand(ctx context.Context, def commandDef, cmd map[string]any) (map[string]any, error) {
	suffix := def.key
	if def.spanName != nil {
		suffix = def.spanName(cmd)
	}
	ctx, cmdSpan := trace.StartSpan(ctx, "beanjamin::"+suffix)
	defer cmdSpan.End()

	res, err := def.run(s, ctx, cmd)
	if err != nil {
		s.logger.Errorw("DoCommand", "error", err)
	}
	return res, err
}

func (s *beanjaminCoffee) handleOpenGripper(ctx context.Context) (map[string]any, error) {
	if s.gripper == nil {
		return nil, fmt.Errorf("no gripper configured")
	}
	// claimToFreeClaws, not claimArm (nor in close_gripper): opening the claws
	// is what frees them from a locked portafilter, and the gripper moves
	// nothing else.
	cancelCtx, err := s.claimToFreeClaws("open_gripper")
	if err != nil {
		return nil, err
	}
	defer s.lease.release()
	defer s.startDirectRun(ctx, cancelCtx, "open_gripper")()
	if err := s.openGripper(ctx); err != nil {
		return nil, fmt.Errorf("failed to open gripper: %w", err)
	}
	return map[string]any{"status": "opened"}, nil
}

func (s *beanjaminCoffee) handleCloseGripper(ctx context.Context) (map[string]any, error) {
	if s.gripper == nil {
		return nil, fmt.Errorf("no gripper configured")
	}
	cancelCtx, err := s.claimToFreeClaws("close_gripper")
	if err != nil {
		return nil, err
	}
	defer s.lease.release()
	defer s.startDirectRun(ctx, cancelCtx, "close_gripper")()
	var grabbed bool
	err = s.handOff(ctx, move{name: "close gripper", run: func(ctx context.Context) error {
		var err error
		grabbed, err = s.gripper.Grab(ctx, nil)
		return err
	}})
	if err != nil {
		return nil, fmt.Errorf("failed to close gripper: %w", err)
	}
	return map[string]any{"status": "closed", "grabbed": grabbed}, nil
}

func stringsToAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, v := range ss {
		out[i] = v
	}
	return out
}
