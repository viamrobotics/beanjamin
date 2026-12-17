package coffee

import (
	"slices"
	"testing"

	"github.com/golang/geo/r3"
)

func TestPickupGetters(t *testing.T) {
	if got := pickupMaxAttempts(0); got != defaultCupPickupMaxAttempts {
		t.Errorf("pickupMaxAttempts(0) = %d, want %d", got, defaultCupPickupMaxAttempts)
	}
	if got := pickupMaxAttempts(7); got != 7 {
		t.Errorf("pickupMaxAttempts(7) = %d, want 7", got)
	}
}

func TestHookOrderStartsAfterLastGrabAndWraps(t *testing.T) {
	cases := []struct {
		start, n int
		want     []int
	}{
		{0, 4, []int{0, 1, 2, 3}},
		{2, 4, []int{2, 3, 0, 1}},
		{5, 4, []int{1, 2, 3, 0}},
		{0, 1, []int{0}},
	}
	for _, c := range cases {
		if got := hookOrder(c.start, c.n); !slices.Equal(got, c.want) {
			t.Errorf("hookOrder(%d, %d) = %v, want %v", c.start, c.n, got, c.want)
		}
	}
}

func TestMugPickupTargetUsesRackHooks(t *testing.T) {
	s := &beanjaminCoffee{cfg: &Config{
		MugHanging:   true,
		MugRackHooks: []WorldPoint{{X: 776.2, Y: 215.5, Z: 292}, {X: 709.1, Y: 331.8, Z: 292}},
	}}
	tgt := s.mugPickupTarget()
	want := []r3.Vector{{X: 776.2, Y: 215.5, Z: 292}, {X: 709.1, Y: 331.8, Z: 292}}
	if !slices.Equal(tgt.hooks, want) {
		t.Fatalf("hooks = %v, want %v", tgt.hooks, want)
	}
	if !tgt.hanging || !tgt.graspZFromGeom {
		t.Errorf("rack hooks must keep the hanging grab: hanging=%v graspZFromGeom=%v", tgt.hanging, tgt.graspZFromGeom)
	}

	s.cfg.MugHanging, s.cfg.MugRackHooks = false, nil
	if shelf := s.mugPickupTarget(); shelf.hanging || shelf.hooks != nil || shelf.shieldFrame != cleanMugAreaShieldFrameName {
		t.Errorf("without mug_hanging the mug comes off the shelf: hanging=%v hooks=%v shield=%q", shelf.hanging, shelf.hooks, shelf.shieldFrame)
	}
}
