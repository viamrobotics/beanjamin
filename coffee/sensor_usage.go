package coffee

import (
	"context"
	"encoding/json"

	"go.viam.com/rdk/components/sensor"

	"beanjamin/coffee/order"
)

func (s *beanjaminCoffee) countUsage(ctx context.Context, label, field string, delta float64) {
	s.handOffEffect(func() { s.incrementSensorReading(ctx, s.usageSensor, label, field, delta) })
}

func (s *beanjaminCoffee) incrementSensorReading(ctx context.Context, sen sensor.Sensor, label, field string, delta float64) {
	logger := s.activeOrderLogger()
	if sen == nil {
		return
	}
	readings, ok := s.readSensorFields(ctx, sen, label)
	if !ok {
		return
	}
	current, ok := numericReading(readings[field])
	if !ok {
		logger.Warnf("usage sensor %s: %s = %#v is not numeric, skipping update", label, field, readings[field])
		return
	}
	readings[field] = current + delta
	s.setSensorReadings(ctx, sen, label, readings)
}

func (s *beanjaminCoffee) setSensorReading(ctx context.Context, sen sensor.Sensor, label, field string, value float64) {
	if sen == nil {
		return
	}
	readings, ok := s.readSensorFields(ctx, sen, label)
	if !ok {
		return
	}
	readings[field] = value
	s.setSensorReadings(ctx, sen, label, readings)
}

func (s *beanjaminCoffee) readSensorFields(ctx context.Context, sen sensor.Sensor, label string) (map[string]any, bool) {
	logger := s.activeOrderLogger()
	readings, err := sen.Readings(ctx, nil)
	if err != nil {
		logger.Warnf("usage sensor %s: read failed, skipping update: %v", label, err)
		return nil, false
	}
	out := make(map[string]any, len(readings)+1)
	for k, v := range readings {
		out[k] = v
	}
	return out, true
}

func (s *beanjaminCoffee) setSensorReadings(ctx context.Context, sen sensor.Sensor, label string, readings map[string]any) {
	logger := s.activeOrderLogger()
	_, err := sen.DoCommand(ctx, map[string]any{"set": readings})
	if err != nil {
		logger.Warnf("usage sensor %s: set failed: %v", label, err)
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
