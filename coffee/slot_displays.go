package coffee

import (
	"context"
	"sync"
	"time"

	genericcomponent "go.viam.com/rdk/components/generic"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/resource"
)

const (
	slotDisplayClearAfter  = 10 * time.Minute
	slotDisplayCallTimeout = 5 * time.Second
)

type slotDisplays struct {
	logger     logging.Logger
	clearAfter time.Duration
	displays   []*slotDisplay
	ctx        context.Context
	cancel     context.CancelFunc
}

type slotDisplay struct {
	name string
	res  resource.Resource

	mu    sync.Mutex
	gen   uint64
	timer *time.Timer
}

func newSlotDisplays(deps resource.Dependencies, names []string, logger logging.Logger) *slotDisplays {
	if len(names) == 0 {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	sd := &slotDisplays{
		logger:     logger,
		clearAfter: slotDisplayClearAfter,
		displays:   make([]*slotDisplay, len(names)),
		ctx:        ctx,
		cancel:     cancel,
	}
	for i, name := range names {
		res, ok := deps[genericcomponent.Named(name)]
		if !ok {
			logger.Warnf("serving_slot_displays[%d] %q not available; slot %d will show no name", i, name, i+1)
			continue
		}
		d := &slotDisplay{name: name, res: res}
		sd.displays[i] = d
		go sd.clear(d, 0)
	}
	return sd
}

func (sd *slotDisplays) show(slot int, customer, drink string) {
	if sd == nil || slot < 0 || slot >= len(sd.displays) || sd.displays[slot] == nil {
		return
	}
	d := sd.displays[slot]
	go func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if sd.ctx.Err() != nil {
			return
		}
		d.gen++
		gen := d.gen
		if d.timer != nil {
			d.timer.Stop()
		}
		d.timer = time.AfterFunc(sd.clearAfter, func() { sd.clear(d, gen) })

		if err := sd.command(d, map[string]any{"command": "backlight", "on": true}); err != nil {
			sd.logger.Warnf("serving slot %d display %q: turning backlight on: %v", slot+1, d.name, err)
		}
		if err := sd.command(d, map[string]any{"command": "write_lines", "lines": []any{customer, drink}}); err != nil {
			sd.logger.Warnf("serving slot %d display %q: writing %q / %q: %v", slot+1, d.name, customer, drink, err)
		}
	}()
}

func (sd *slotDisplays) clear(d *slotDisplay, gen uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gen != gen || sd.ctx.Err() != nil {
		return
	}
	if err := sd.command(d, map[string]any{"command": "clear"}); err != nil {
		sd.logger.Warnf("serving slot display %q: clearing: %v", d.name, err)
	}
	if err := sd.command(d, map[string]any{"command": "backlight", "on": false}); err != nil {
		sd.logger.Warnf("serving slot display %q: turning backlight off: %v", d.name, err)
	}
}

func (sd *slotDisplays) command(d *slotDisplay, cmd map[string]any) error {
	ctx, cancel := context.WithTimeout(sd.ctx, slotDisplayCallTimeout)
	defer cancel()
	_, err := d.res.DoCommand(ctx, cmd)
	return err
}

func (sd *slotDisplays) close() {
	if sd == nil {
		return
	}
	sd.cancel()
	for _, d := range sd.displays {
		if d == nil {
			continue
		}
		d.mu.Lock()
		if d.timer != nil {
			d.timer.Stop()
		}
		d.mu.Unlock()
	}
}
