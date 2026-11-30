package coffee

import (
	"testing"

	"go.viam.com/rdk/logging"
)

func TestActiveOrderLogger_FallbackAndHandoff(t *testing.T) {
	s, _ := newTestCoffee(t, nil)

	if got := s.activeOrderLogger(); got != s.logger {
		t.Fatal("idle activeOrderLogger() should return the base logger")
	}

	orderLogger := s.logger.WithFields("order_id", "order-abc")
	s.activeLogger.Store(&orderLogger)
	if got := s.activeOrderLogger(); got != orderLogger {
		t.Fatal("active activeOrderLogger() should return the published order logger")
	}

	s.activeLogger.Store(nil)
	if got := s.activeOrderLogger(); got != s.logger {
		t.Fatal("after clearing, activeOrderLogger() should return the base logger again")
	}
}

func TestActiveOrderLogger_TagsOrderID(t *testing.T) {
	base, observed := logging.NewObservedTestLogger(t)
	s := &beanjaminCoffee{logger: base}

	orderLogger := base.WithFields("order_id", "order-xyz")
	s.activeLogger.Store(&orderLogger)

	s.activeOrderLogger().Infof("brewing step")

	for _, e := range observed.All() {
		if e.Message != "brewing step" {
			continue
		}
		if v, ok := e.ContextMap()["order_id"]; ok && v == "order-xyz" {
			return
		}
		t.Fatalf("log entry %q missing order_id field: context=%v", e.Message, e.ContextMap())
	}
	t.Fatalf("expected a log entry %q, got %+v", "brewing step", observed.All())
}
