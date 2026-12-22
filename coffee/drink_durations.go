package coffee

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"go.viam.com/rdk/logging"

	"beanjamin/coffee/order"
)

const (
	drinkDurationsFile  = "drink-durations.json"
	drinkDurationWindow = 10
)

type drinkDuration struct {
	Drink   string  `json:"drink"`
	Seconds float64 `json:"seconds"`
}

type drinkDurationStore struct {
	mu      sync.Mutex
	entries []drinkDuration
	path    string
}

func newDrinkDurationStore(logger logging.Logger) *drinkDurationStore {
	d := &drinkDurationStore{}
	dir := os.Getenv("VIAM_MODULE_DATA")
	if dir == "" {
		logger.Warnf("drink durations: VIAM_MODULE_DATA is unset — wait-time estimates will " +
			"be kept in memory only and reset on every reconfigure")
		return d
	}
	d.path = filepath.Join(dir, drinkDurationsFile)

	raw, err := os.ReadFile(d.path)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warnf("drink durations: reading %s: %v — starting without wait-time history", d.path, err)
		}
		return d
	}
	var entries []drinkDuration
	if err := json.Unmarshal(raw, &entries); err != nil {
		logger.Warnf("drink durations: %s is not valid JSON: %v — starting without wait-time history", d.path, err)
		return d
	}
	d.entries = trimToWindow(entries)
	return d
}

func trimToWindow(entries []drinkDuration) []drinkDuration {
	seen := map[string]int{}
	keep := make([]bool, len(entries))
	n := 0
	for i := len(entries) - 1; i >= 0; i-- {
		seen[entries[i].Drink]++
		if seen[entries[i].Drink] <= drinkDurationWindow {
			keep[i] = true
			n++
		}
	}
	out := make([]drinkDuration, 0, n)
	for i, e := range entries {
		if keep[i] {
			out = append(out, e)
		}
	}
	return out
}

func (d *drinkDurationStore) record(logger logging.Logger, drink string, took time.Duration) {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.entries = trimToWindow(append(d.entries, drinkDuration{Drink: drink, Seconds: took.Seconds()}))
	path := d.path
	var data []byte
	var err error
	if path != "" {
		data, err = json.Marshal(d.entries)
	}
	d.mu.Unlock()

	if path == "" {
		return
	}
	if err == nil {
		err = os.WriteFile(path, data, 0o644)
	}
	if err != nil {
		logger.Warnf("drink durations: persisting to %s: %v", path, err)
	}
}

func (d *drinkDurationStore) estimates() (perDrink map[string]time.Duration, overall time.Duration, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.entries) == 0 {
		return nil, 0, false
	}
	sums := map[string]float64{}
	counts := map[string]int{}
	var total float64
	for _, e := range d.entries {
		sums[e.Drink] += e.Seconds
		counts[e.Drink]++
		total += e.Seconds
	}
	perDrink = make(map[string]time.Duration, len(sums))
	for drink, sum := range sums {
		perDrink[drink] = secondsToDuration(sum / float64(counts[drink]))
	}
	return perDrink, secondsToDuration(total / float64(len(d.entries))), true
}

func (d *drinkDurationStore) expectedWait(orders []order.Order, currentID string, now time.Time) (time.Duration, bool) {
	if d == nil {
		return 0, false
	}
	perDrink, overall, ok := d.estimates()
	if !ok {
		return 0, false
	}
	var wait time.Duration
	for _, o := range orders {
		if !o.CompletedAt.IsZero() {
			continue
		}
		est, known := perDrink[o.Drink]
		if !known {
			est = overall
		}
		if o.ID == currentID && !o.StartedAt.IsZero() {
			est = max(est-now.Sub(o.StartedAt), 0)
		}
		wait += est
	}
	return wait, true
}

func secondsToDuration(sec float64) time.Duration {
	return time.Duration(sec * float64(time.Second))
}
