package coffee

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"sync"
	"testing"

	"go.viam.com/rdk/components/sensor"
	"go.viam.com/rdk/resource"
)

type fakeUsageSensor struct {
	resource.Named
	resource.AlwaysRebuild
	resource.TriviallyCloseable

	mu         sync.Mutex
	readings   map[string]any
	readErr    error
	doErr      error
	doCommands []map[string]any
	afterRead  func()
}

func newFakeUsageSensor(readings map[string]any) *fakeUsageSensor {
	return &fakeUsageSensor{
		Named:    resource.NewName(sensor.API, "usage-test").AsNamed(),
		readings: readings,
	}
}

func (f *fakeUsageSensor) Readings(_ context.Context, _ map[string]any) (map[string]any, error) {
	f.mu.Lock()
	if f.readErr != nil {
		f.mu.Unlock()
		return nil, f.readErr
	}
	out := maps.Clone(f.readings)
	afterRead := f.afterRead
	f.mu.Unlock()
	if afterRead != nil {
		afterRead()
	}
	return out, nil
}

func (f *fakeUsageSensor) DoCommand(_ context.Context, cmd map[string]any) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.doCommands = append(f.doCommands, cmd)
	if f.doErr != nil {
		return nil, f.doErr
	}
	if v, ok := cmd["set"].(map[string]any); ok {
		f.readings = maps.Clone(v)
	}
	if patch, ok := cmd["merge"].(map[string]any); ok {
		if f.readings == nil {
			f.readings = map[string]any{}
		}
		maps.Copy(f.readings, patch)
	}
	return map[string]any{}, nil
}

func (f *fakeUsageSensor) stored(t *testing.T, field string) float64 {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.readings[field].(float64)
	if !ok {
		t.Fatalf("%q is not a float64: %#v", field, f.readings[field])
	}
	return v
}

func (f *fakeUsageSensor) storedMap() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.readings)
}

func (f *fakeUsageSensor) doCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.doCommands)
}

func (f *fakeUsageSensor) mergeConcurrently(patch map[string]any) {
	f.afterRead = func() {
		f.afterRead = nil
		if _, err := f.DoCommand(context.Background(), map[string]any{"merge": patch}); err != nil {
			panic(err)
		}
	}
}

func TestIncrementSensorReading_KeepsAConcurrentRefill(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	sen := newFakeUsageSensor(map[string]any{"regular_grinds": float64(4), "cleaner_pucks": float64(30)})
	sen.mergeConcurrently(map[string]any{"cleaner_pucks": 0.0})
	s.incrementSensorReading(context.Background(), sen, "grinder", "regular_grinds", 1)
	if got := sen.stored(t, "cleaner_pucks"); got != 0 {
		t.Errorf("cleaner_pucks = %v after a refill landed mid-update, want 0", got)
	}
	if got := sen.stored(t, "regular_grinds"); got != 5 {
		t.Errorf("regular_grinds = %v, want 5", got)
	}
}

func TestSetSensorReading_WritesOnlyItsKey(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	sen := newFakeUsageSensor(map[string]any{"successful_consecutive_orders": float64(7), "cleaner_pucks": float64(30)})
	s.setSensorReading(context.Background(), sen, "consecutive orders", "successful_consecutive_orders", 0)
	want := map[string]any{"merge": map[string]any{"successful_consecutive_orders": 0.0}}
	if got := sen.doCommands; len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("DoCommands = %#v, want only %#v", got, want)
	}
}

func TestIncrementSensorReading_ExistingValue(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	sen := newFakeUsageSensor(map[string]any{"regular_grinds": float64(4)})
	s.incrementSensorReading(context.Background(), sen, "grinder", "regular_grinds", 1)
	if got := sen.stored(t, "regular_grinds"); got != 5 {
		t.Fatalf("grinds = %v, want 5", got)
	}
}

func TestIncrementSensorReading_MissingFieldStartsAtZero(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	sen := newFakeUsageSensor(map[string]any{})
	s.incrementSensorReading(context.Background(), sen, "grinder", "regular_grinds", 1)
	if got := sen.stored(t, "regular_grinds"); got != 1 {
		t.Fatalf("grinds = %v, want 1", got)
	}
}

func TestIncrementSensorReading_IntFieldAccepted(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	sen := newFakeUsageSensor(map[string]any{"regular_grinds": 7})
	s.incrementSensorReading(context.Background(), sen, "grinder", "regular_grinds", 1)
	if got := sen.stored(t, "regular_grinds"); got != 8 {
		t.Fatalf("grinds = %v, want 8", got)
	}
}

func TestIncrementSensorReading_NonNumericSkipsWrite(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	sen := newFakeUsageSensor(map[string]any{"regular_grinds": "oops"})
	s.incrementSensorReading(context.Background(), sen, "grinder", "regular_grinds", 1)
	if n := sen.doCount(); n != 0 {
		t.Fatalf("expected no DoCommand for non-numeric field, got %d", n)
	}
}

func TestIncrementSensorReading_JSONNumberAccepted(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	sen := newFakeUsageSensor(map[string]any{"regular_grinds": json.Number("4")})
	s.incrementSensorReading(context.Background(), sen, "grinder", "regular_grinds", 1)
	if got := sen.stored(t, "regular_grinds"); got != 5 {
		t.Fatalf("grinds = %v, want 5", got)
	}
}

func TestIncrementSensorReading_DistinctKeysOnOneSensor(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	sen := newFakeUsageSensor(map[string]any{
		"regular_grinds":                float64(2),
		"decaf_grinds":                  float64(5),
		"water_used":                    float64(10),
		"cleaner_pucks":                 float64(1),
		"successful_consecutive_orders": float64(3),
	})
	s.incrementSensorReading(context.Background(), sen, "grinder", "regular_grinds", 1)
	if got := sen.stored(t, "regular_grinds"); got != 3 {
		t.Fatalf("regular_grinds = %v, want 3", got)
	}
	s.incrementSensorReading(context.Background(), sen, "water", "water_used", 1.5)
	if got := sen.stored(t, "water_used"); got != 11.5 {
		t.Fatalf("usage = %v, want 11.5", got)
	}
	s.incrementSensorReading(context.Background(), sen, "decaf grinder", "decaf_grinds", 1)
	if got := sen.stored(t, "decaf_grinds"); got != 6 {
		t.Fatalf("decaf_grinds = %v, want 6", got)
	}
}

func TestIncrementSensorReading_PreservesOtherKeys(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	sen := newFakeUsageSensor(map[string]any{
		"regular_grinds":                float64(2),
		"decaf_grinds":                  float64(5),
		"water_used":                    float64(10),
		"cleaner_pucks":                 float64(1),
		"successful_consecutive_orders": float64(3),
	})
	s.incrementSensorReading(context.Background(), sen, "grinder", "regular_grinds", 1)
	set := sen.storedMap()
	want := map[string]float64{
		"regular_grinds":                3, // the only key that changed
		"decaf_grinds":                  5,
		"water_used":                    10,
		"cleaner_pucks":                 1,
		"successful_consecutive_orders": 3,
	}
	if len(set) != len(want) {
		t.Fatalf("set has %d keys, want %d: %#v", len(set), len(want), set)
	}
	for k, v := range want {
		if got, _ := set[k].(float64); got != v {
			t.Errorf("set[%q] = %v, want %v", k, set[k], v)
		}
	}
}

func TestSetSensorReading_PreservesOtherKeys(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	sen := newFakeUsageSensor(map[string]any{
		"regular_grinds":                float64(2),
		"cleaner_pucks":                 float64(4),
		"successful_consecutive_orders": float64(7),
	})
	s.setSensorReading(context.Background(), sen, "consecutive orders", "successful_consecutive_orders", 0)
	set := sen.storedMap()
	want := map[string]float64{
		"regular_grinds":                2,
		"cleaner_pucks":                 4,
		"successful_consecutive_orders": 0, // the only key that changed
	}
	if len(set) != len(want) {
		t.Fatalf("set has %d keys, want %d: %#v", len(set), len(want), set)
	}
	for k, v := range want {
		if got, _ := set[k].(float64); got != v {
			t.Errorf("set[%q] = %v, want %v", k, set[k], v)
		}
	}
}

func TestIncrementSensorReading_ReadErrorSkipsWrite(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	sen := newFakeUsageSensor(map[string]any{"regular_grinds": float64(4)})
	sen.readErr = errors.New("boom")
	s.incrementSensorReading(context.Background(), sen, "grinder", "regular_grinds", 1)
	if n := sen.doCount(); n != 0 {
		t.Fatalf("expected no DoCommand on read error, got %d", n)
	}
}

func TestIncrementSensorReading_WriteErrorIsBestEffort(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	sen := newFakeUsageSensor(map[string]any{"regular_grinds": float64(4)})
	sen.doErr = errors.New("boom")
	s.incrementSensorReading(context.Background(), sen, "grinder", "regular_grinds", 1)
	if n := sen.doCount(); n != 1 {
		t.Fatalf("expected one DoCommand attempt, got %d", n)
	}
}

func TestIncrementSensorReading_NilSensorNoOp(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	s.incrementSensorReading(context.Background(), nil, "grinder", "regular_grinds", 1)
}

func TestSetSensorReading_NilSensorNoOp(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	s.setSensorReading(context.Background(), nil, "consecutive orders", "successful_consecutive_orders", 0)
}

func TestConsecutiveOrders_SuccessIncrementsResetOnFailure(t *testing.T) {
	s, _ := newTestCoffee(t, nil)
	sen := newFakeUsageSensor(map[string]any{"successful_consecutive_orders": float64(3)})

	s.incrementSensorReading(context.Background(), sen, "consecutive orders", "successful_consecutive_orders", 1)
	if got := sen.stored(t, "successful_consecutive_orders"); got != 4 {
		t.Fatalf("after success = %v, want 4", got)
	}

	s.setSensorReading(context.Background(), sen, "consecutive orders", "successful_consecutive_orders", 0)
	if got := sen.stored(t, "successful_consecutive_orders"); got != 0 {
		t.Fatalf("after failure = %v, want 0", got)
	}
}

func TestWaterDelta(t *testing.T) {
	for _, tc := range []struct {
		drink string
		want  float64
	}{
		{"espresso", 1},
		{"lungo", 1.5},
		{"iced_coffee", 1.5},
		{"iced_latte", 1.5},
		{"americano", 1.5},
		{"hot_water", 2.0},
		{"unknown", 1},
	} {
		if got := waterDelta(tc.drink); got != tc.want {
			t.Errorf("waterDelta(%q) = %v, want %v", tc.drink, got, tc.want)
		}
	}
}

func TestCupCounter(t *testing.T) {
	for _, tc := range []struct {
		drink, label, key string
	}{
		{"americano", "mugs", "mugs_used"},
		{"hot_water", "mugs", "mugs_used"},
		{"espresso", "espresso cups", "espresso_cups_used"},
		{"lungo", "espresso cups", "espresso_cups_used"},
		{"iced_coffee", "espresso cups", "espresso_cups_used"},
	} {
		label, key := cupCounter(tc.drink)
		if label != tc.label || key != tc.key {
			t.Errorf("cupCounter(%q) = (%q, %q), want (%q, %q)", tc.drink, label, key, tc.label, tc.key)
		}
	}
}
