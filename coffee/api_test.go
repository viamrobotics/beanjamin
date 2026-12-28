package coffee

import (
	"context"
	"errors"
	"testing"
	"time"

	"beanjamin/coffee/order"
	"beanjamin/coffee/speech"

	"go.viam.com/rdk/logging"
)

func newStatusService(t *testing.T, cfg *Config) *beanjaminCoffee {
	t.Helper()
	if cfg == nil {
		cfg = &Config{}
	}
	return &beanjaminCoffee{
		cfg:    cfg,
		logger: logging.NewTestLogger(t),
		queue:  order.NewQueue(),
	}
}

func TestSetStepReflectedInStatus(t *testing.T) {
	s := newStatusService(t, &Config{})
	s.setStep(stepBrewing)

	st, err := s.Status(context.Background())
	if err != nil {
		t.Fatalf("Status error: %v", err)
	}
	if st["current_step"] != stepBrewing {
		t.Errorf("current_step = %v, want %q", st["current_step"], stepBrewing)
	}
}

func TestStatusReportsQueueAndFlags(t *testing.T) {
	s := newStatusService(t, &Config{BeanOptions: []BeanOption{{Name: "decaf"}}, CanServeIcedLatte: true, MilkOptions: testMilks})
	s.queue.Enqueue(order.Order{ID: "o1", Drink: "espresso", CustomerName: "Ada", RawStep: "Grinding"})
	s.queue.Enqueue(order.Order{ID: "o2", Drink: "lungo", Beans: "decaf", CustomerName: "Grace"})
	s.queue.Enqueue(order.Order{ID: "o3", Drink: "iced_latte", CustomerName: "Edsger", Milk: "oat"})

	st, err := s.Status(context.Background())
	if err != nil {
		t.Fatalf("Status error: %v", err)
	}

	if got, ok := st["count"].(float64); !ok || got != 3 {
		t.Errorf("count = %v (%T), want float64(3)", st["count"], st["count"])
	}
	if got, ok := st["bean_options"].([]any); !ok || len(got) != 2 || got[0] != "regular" || got[1] != "decaf" {
		t.Errorf("bean_options = %#v, want [regular decaf]", st["bean_options"])
	}
	// []any, not []string: structpb rejects typed slices.
	if milks, ok := st["milk_options"].([]any); !ok || len(milks) != 2 || milks[0] != "whole" || milks[1] != "oat" {
		t.Errorf("milk_options = %v (%T), want []any{whole, oat}", st["milk_options"], st["milk_options"])
	}
	if st["is_paused"] != false || st["is_busy"] != false {
		t.Errorf("is_paused/is_busy = %v/%v, want false/false", st["is_paused"], st["is_busy"])
	}
	if st["can_serve_decaf"] != true {
		t.Errorf("can_serve_decaf = %v, want true for clients that predate bean_options", st["can_serve_decaf"])
	}
	orders, ok := st["orders"].([]any)
	if !ok || len(orders) != 3 {
		t.Fatalf("orders = %v, want a 3-element []any", st["orders"])
	}
	o2 := orders[1].(map[string]any)
	if o2["drink"] != "decaf_lungo" || o2["beans"] != "decaf" {
		t.Errorf("order o2 drink/beans = %v/%v, want decaf_lungo/decaf", o2["drink"], o2["beans"])
	}
	if milk := orders[2].(map[string]any)["milk"]; milk != "oat" {
		t.Errorf("iced latte order milk = %v, want oat", milk)
	}
}

func TestStatusOmitsMilkOptionsWithoutIcedLatte(t *testing.T) {
	s := newStatusService(t, &Config{MilkOptions: testMilks})
	st, err := s.Status(context.Background())
	if err != nil {
		t.Fatalf("Status error: %v", err)
	}
	if v, ok := st["milk_options"]; ok {
		t.Errorf("milk_options = %v, want absent when can_serve_iced_latte is off", v)
	}
}

func TestStatusReportsMugDrinksAvailable(t *testing.T) {
	for _, want := range []bool{true, false} {
		s := newStatusService(t, &Config{CanServeMugDrinks: want})
		st, err := s.Status(context.Background())
		if err != nil {
			t.Fatalf("Status error: %v", err)
		}
		if got, ok := st["mug_drinks_available"].(bool); !ok || got != want {
			t.Errorf("mug_drinks_available = %v, want %v", st["mug_drinks_available"], want)
		}
	}
}

func TestStatusReportsWithinKeepAliveHours(t *testing.T) {
	everyDay := map[time.Weekday]bool{}
	for d := time.Sunday; d <= time.Saturday; d++ {
		everyDay[d] = true
	}
	tests := []struct {
		name   string
		window *keepAliveWindow
		want   any
	}{
		{"always open", &keepAliveWindow{loc: time.UTC, endMin: 24 * 60, days: everyDay}, true},
		{"no open days", &keepAliveWindow{loc: time.UTC, endMin: 24 * 60}, false},
		{"keepalive not configured", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStatusService(t, nil)
			s.keepAliveWindow = tt.window
			st, err := s.Status(context.Background())
			if err != nil {
				t.Fatalf("Status error: %v", err)
			}
			if got := st["within_keepalive_hours"]; got != tt.want {
				t.Errorf("within_keepalive_hours = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStatusReportsFaultActive(t *testing.T) {
	s := newStatusService(t, &Config{})
	s.faultAlarm = speech.NewFaultAlarm(nil, s.logger)
	s.notifyOrderReading(order.Reading{
		Order:   order.Order{ID: "order-1", Drink: "espresso"},
		ExecErr: errors.New("boom"),
	})
	st, err := s.Status(context.Background())
	if err != nil {
		t.Fatalf("Status error: %v", err)
	}
	if active, _ := st["fault_active"].(bool); !active {
		t.Errorf("fault_active = %v, want true", st["fault_active"])
	}
}

func TestDoCommandDispatch(t *testing.T) {
	ctx := context.Background()
	s := newStatusService(t, &Config{})
	s.queue.Enqueue(order.Order{ID: "o1", Drink: "espresso"})

	res, err := s.DoCommand(ctx, map[string]any{"get_queue": true})
	if err != nil {
		t.Fatalf("get_queue error: %v", err)
	}
	if got, _ := res["count"].(float64); got != 1 {
		t.Errorf("get_queue count = %v, want 1", res["count"])
	}

	if _, err := s.DoCommand(ctx, map[string]any{"clear_queue": true}); err != nil {
		t.Fatalf("clear_queue error: %v", err)
	}
	if s.queue.Len() != 0 {
		t.Errorf("after clear_queue, queue Len = %d, want 0", s.queue.Len())
	}

	if _, err := s.DoCommand(ctx, map[string]any{"run_cup_flow": float64(0)}); err == nil {
		t.Error("run_cup_flow with count 0 should error")
	}

	mustClaim(t, s, "test sequence")
	if _, err := s.DoCommand(ctx, map[string]any{"execute_action": "open_door"}); err == nil {
		t.Error("open_door action should error when a sequence is already running")
	}
	s.lease.release()

	if _, err := s.DoCommand(ctx, map[string]any{"action": "teleport"}); err == nil {
		t.Error("unknown action should error")
	}
	if _, err := s.DoCommand(ctx, map[string]any{"nonsense": true}); err == nil {
		t.Error("unknown command should error")
	}
}

func TestDoCommandNonStringActionFallsThrough(t *testing.T) {
	s := newStatusService(t, &Config{})
	ctx := context.Background()
	for _, key := range []string{"execute_action", "action"} {
		if _, err := s.DoCommand(ctx, map[string]any{key: 123}); err == nil {
			t.Errorf("%s with a non-string value should fall through to the unknown-command error", key)
		}
	}
}
