package coffee

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"beanjamin/coffee/order"
)

const (
	iceProbeInterval = 5 * time.Second
	iceProbeTimeout  = 3 * time.Second
)

type iceHealth struct {
	mu      sync.Mutex
	checked bool
	ok      bool
	reason  string
}

func (h *iceHealth) set(ok bool, reason string) (changed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	changed = !h.checked || h.ok != ok
	h.checked, h.ok, h.reason = true, ok, reason
	return changed
}

func (h *iceHealth) get() (ok bool, reason string, checked bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ok, h.reason, h.checked
}

func (s *beanjaminCoffee) probeIce(ctx context.Context) (bool, string) {
	ok, reason := s.readIcePin(ctx)
	if s.iceHealth.set(ok, reason) {
		if ok {
			s.logger.Infof("ice machine reachable: iced drinks available")
		} else {
			s.logger.Warnf("ice machine unreachable, iced drinks unavailable: %s", reason)
		}
	}
	return ok, reason
}

func (s *beanjaminCoffee) readIcePin(ctx context.Context) (bool, string) {
	if s.iceBoard == nil {
		return false, "no ice board configured (set ice_board_name)"
	}
	ctx, cancel := context.WithTimeout(ctx, iceProbeTimeout)
	defer cancel()
	pin, err := s.iceBoard.GPIOPinByName(s.icePinName())
	if err != nil {
		return false, fmt.Sprintf("get ice pin %q: %v", s.icePinName(), err)
	}
	if _, err := pin.Get(ctx, nil); err != nil {
		return false, fmt.Sprintf("read ice pin %q: %v", s.icePinName(), err)
	}
	return true, ""
}

func (s *beanjaminCoffee) iceAvailability() (bool, string) {
	ok, reason, checked := s.iceHealth.get()
	if !checked {
		return false, "ice machine not checked yet"
	}
	return ok, reason
}

func (s *beanjaminCoffee) requireIce(ctx context.Context, drink string) error {
	if !order.IsIced(drink) {
		return nil
	}
	if ok, reason := s.probeIce(ctx); !ok {
		return fmt.Errorf("%w: %s", errIceUnavailable, reason)
	}
	return nil
}

var errIceUnavailable = errors.New("ice machine unavailable")

func (s *beanjaminCoffee) iceHealthLoop() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-s.queueStop
		cancel()
	}()
	ticker := time.NewTicker(iceProbeInterval)
	defer ticker.Stop()
	for {
		s.probeIce(ctx)
		select {
		case <-s.queueStop:
			return
		case <-ticker.C:
		}
	}
}
