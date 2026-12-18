// Package diagnosticssensor registers a viam:beanjamin:diagnostics-sensor model
// that implements the rdk:component:sensor API. The coffee service hands it one
// reading per diagnostic scan (the counts and scores the arm measured while the
// machine was resting); each is returned once from Readings, so data capture
// stores every scan exactly once.
package diagnosticssensor

import (
	"context"
	"maps"
	"sync"

	"go.viam.com/rdk/components/sensor"
	"go.viam.com/rdk/data"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/module/trace"
	"go.viam.com/rdk/resource"
)

// Model queues one reading per diagnostic scan. When the queue is empty,
// Readings returns data.ErrNoCaptureToStore (for Data Management capture filtering).
var Model = resource.NewModel("viam", "beanjamin", "diagnostics-sensor")

func init() {
	resource.RegisterComponent(sensor.API, Model,
		resource.Registration[sensor.Sensor, *Config]{
			Constructor: newDiagnosticsSensor,
		})
}

// Config has no attributes; name the component in the coffee service's
// diagnostic_scan config instead.
type Config struct{}

func (cfg *Config) Validate(string) ([]string, []string, error) {
	return nil, nil, nil
}

// maxPending bounds the readings kept while nothing captures them, so a sensor
// without data capture doesn't grow without limit. A scan runs at most once per
// keep-alive purge, so this is days of scans.
const maxPending = 100

type diagnosticsSensor struct {
	resource.AlwaysRebuild

	name   resource.Name
	logger logging.Logger

	mu      sync.Mutex
	pending []map[string]any
	latest  map[string]any
}

func newDiagnosticsSensor(_ context.Context, _ resource.Dependencies, rawConf resource.Config, logger logging.Logger) (sensor.Sensor, error) {
	if _, err := resource.NativeConfig[*Config](rawConf); err != nil {
		return nil, err
	}
	return &diagnosticsSensor{name: rawConf.ResourceName(), logger: logger}, nil
}

func (s *diagnosticsSensor) Name() resource.Name {
	return s.name
}

func (s *diagnosticsSensor) Status(context.Context) (map[string]any, error) {
	return map[string]any{}, nil
}

func (s *diagnosticsSensor) Readings(ctx context.Context, _ map[string]any) (map[string]any, error) {
	_, span := trace.StartSpan(ctx, "diagnostics-sensor::Readings")
	defer span.End()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) == 0 {
		return nil, data.ErrNoCaptureToStore
	}
	payload := s.pending[0]
	s.pending[0] = nil
	s.pending = s.pending[1:]
	return payload, nil
}

// DoCommand answers {"get_latest": true} with the last scan's reading under
// "reading" (absent before the first scan since the module started), for a
// client that wants the current state without querying captured data.
func (s *diagnosticsSensor) DoCommand(ctx context.Context, cmd map[string]any) (map[string]any, error) {
	_, span := trace.StartSpan(ctx, "diagnostics-sensor::DoCommand")
	defer span.End()
	if _, ok := cmd["get_latest"]; !ok {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.latest == nil {
		return map[string]any{}, nil
	}
	return map[string]any{"reading": maps.Clone(s.latest)}, nil
}

func (*diagnosticsSensor) Close(context.Context) error {
	return nil
}

// PushDiagnosticReading queues r as the payload of a future Readings call and
// keeps it as the latest. The coffee service calls it after each scan, complete
// or not.
func (s *diagnosticsSensor) PushDiagnosticReading(r map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pending) >= maxPending {
		s.logger.Warnf("diagnostics sensor: %d readings were never captured — dropping the oldest; is data capture on?", len(s.pending))
		s.pending[0] = nil
		s.pending = s.pending[1:]
	}
	s.pending = append(s.pending, r)
	s.latest = r
}
