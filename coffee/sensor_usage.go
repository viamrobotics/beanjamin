package coffee

import (
	"context"
	"encoding/json"

	"go.viam.com/rdk/components/sensor"

	"beanjamin/coffee/order"
)

func (s *beanjaminCoffee) countUsage(label, field string, delta float64) {
	s.handOffCall(func(ctx context.Context) { s.incrementSensorReading(ctx, s.usageSensor, label, field, delta) })
}

func (s *beanjaminCoffee) incrementSensorReading(ctx context.Context, sen sensor.Sensor, label, field string, delta float64) {
	if sen == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, sideCallTimeout)
	defer cancel()
	logger := s.activeOrderLogger()
	readings, err := sen.Readings(ctx, nil)
	if err != nil {
		logger.Warnf("usage sensor %s: read failed, skipping update: %v", label, err)
		return
	}
	current, ok := numericReading(readings[field])
	if !ok {
		logger.Warnf("usage sensor %s: %s = %#v is not numeric, skipping update", label, field, readings[field])
		return
	}
	s.setSensorReading(ctx, sen, label, field, current+delta)
}

func (s *beanjaminCoffee) setSensorReading(ctx context.Context, sen sensor.Sensor, label, field string, value float64) {
	if sen == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, sideCallTimeout)
	defer cancel()
	if _, err := sen.DoCommand(ctx, map[string]any{"merge": map[string]any{field: value}}); err != nil {
		s.activeOrderLogger().Warnf("usage sensor %s: merge failed: %v", label, err)
	}
}

func numericReading(v any) (float64, bool) {
	switch v := v.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, false
		}
		return f, true
	case nil:
		return 0, true
	default:
		return 0, false
	}
}

func grindCounter(beans string) string {
	return beans + "_grinds"
}

func milkPourCounter(milk string) string {
	return milk + "_milk_pours"
}

func spiceDashCounter(spice string) string {
	return spice + "_dashes"
}

func cupCounter(drink string) (label, key string) {
	if order.IsMug(drink) {
		return "mugs", "mugs_used"
	}
	return "espresso cups", "espresso_cups_used"
}

const hotWaterWaterDelta = 2.0

func waterDelta(drink string) float64 {
	if !order.BrewsCoffee(drink) {
		return hotWaterWaterDelta
	}
	if order.IsLungo(drink) {
		return 1.5
	}
	return 1
}
