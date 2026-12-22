package coffee

import (
	"strings"
	"testing"

	"github.com/golang/geo/r3"
)

func TestContainerDimensionsBoxDims(t *testing.T) {
	d := &ContainerDimensions{DiameterMm: 70, HeightMm: 140}
	if got, want := d.boxDims(), (r3.Vector{X: 70, Y: 70, Z: 140}); got != want {
		t.Errorf("boxDims() = %v, want %v", got, want)
	}
}

func TestOrDefault(t *testing.T) {
	if got := orDefault(0, 5); got != 5 {
		t.Errorf("orDefault(0, 5) = %d, want 5", got)
	}
	if got := orDefault(3, 5); got != 3 {
		t.Errorf("orDefault(3, 5) = %d, want 3", got)
	}
	if got := orDefault(-2, 5); got != 5 {
		t.Errorf("orDefault(-2, 5) = %d, want 5 (non-positive falls to default)", got)
	}
	if got := orDefault(2.5, 1.0); got != 2.5 {
		t.Errorf("orDefault(2.5, 1.0) = %v, want 2.5", got)
	}
}

func validMugDrinksConfig() *Config {
	cfg := validBaseConfig()
	cfg.CanServeMugDrinks = true
	cfg.MugRack = &MugRack{FirstGrab: &RelativePose{}, Rows: 2, HooksPerRow: 4, HookSpacingMm: 134, RowSpacingMm: 187}
	cfg.MugDimensions = &ContainerDimensions{DiameterMm: 80, HeightMm: 97}
	cfg.MugHandleDimensions = &HandleDimensions{DepthMm: 39, WidthMm: 15}
	cfg.HotWaterLeverGripRelativePose = &RelativePose{}
	return cfg
}

func TestValidateMugDrinksRequiresFields(t *testing.T) {
	for field, clear := range map[string]func(*Config){
		"mug_rack":                           func(c *Config) { c.MugRack = nil },
		"mug_rack.first_grab":                func(c *Config) { c.MugRack.FirstGrab = nil },
		"mug_rack.hooks_per_row":             func(c *Config) { c.MugRack.HooksPerRow = 0 },
		"mug_rack.hook_spacing_mm":           func(c *Config) { c.MugRack.HookSpacingMm = 0 },
		"mug_rack.row_spacing_mm":            func(c *Config) { c.MugRack.RowSpacingMm = 0 },
		"mug_dimensions":                     func(c *Config) { c.MugDimensions = nil },
		"mug_handle_dimensions":              func(c *Config) { c.MugHandleDimensions = nil },
		"hot_water_lever_grip_relative_pose": func(c *Config) { c.HotWaterLeverGripRelativePose = nil },
	} {
		t.Run(field, func(t *testing.T) {
			cfg := validMugDrinksConfig()
			clear(cfg)
			_, _, err := cfg.Validate("path")
			if err == nil || !strings.Contains(err.Error(), field) {
				t.Fatalf("want error naming %q, got %v", field, err)
			}
		})
	}

	if _, _, err := validMugDrinksConfig().Validate("path"); err != nil {
		t.Fatalf("complete mug config: %v", err)
	}
	single := validMugDrinksConfig()
	single.MugRack = &MugRack{FirstGrab: &RelativePose{}, Rows: 1, HooksPerRow: 1}
	if _, _, err := single.Validate("path"); err != nil {
		t.Fatalf("a one-hook rack needs no spacing: %v", err)
	}

	if _, _, err := validBaseConfig().Validate("path"); err != nil {
		t.Fatalf("flag off needs no mug fields: %v", err)
	}
}

func TestValidateHotChocolate(t *testing.T) {
	cfg := validMugDrinksConfig()
	cfg.CanServeHotChocolate = true
	if _, _, err := cfg.Validate("path"); err != nil {
		t.Fatalf("complete hot chocolate config: %v", err)
	}
	cfg.CanServeMugDrinks = false
	if _, _, err := cfg.Validate("path"); err == nil || !strings.Contains(err.Error(), "can_serve_mug_drinks") {
		t.Fatalf("want an error naming can_serve_mug_drinks, got %v", err)
	}
}

func TestHandleDimensionsValidate(t *testing.T) {
	var nilDims *HandleDimensions
	for name, h := range map[string]*HandleDimensions{
		"nil":        nilDims,
		"zero depth": {DepthMm: 0, WidthMm: 15},
		"zero width": {DepthMm: 39, WidthMm: 0},
	} {
		if err := h.validate("path", "mug_handle_dimensions"); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if err := (&HandleDimensions{DepthMm: 39, WidthMm: 15}).validate("path", "mug_handle_dimensions"); err != nil {
		t.Errorf("valid dims: %v", err)
	}
}

func TestValidateServingRetreatLevelForMugs(t *testing.T) {
	cfg := validMugDrinksConfig()
	cfg.ServingGrabRelativePose = &RelativePose{Y: 20, Z: 4}
	cfg.ServingApproachRelativePose = &RelativePose{Y: -155, Z: 25}
	_, _, err := cfg.Validate("path")
	if err == nil || !strings.Contains(err.Error(), "serving_retreat_relative_pose") {
		t.Fatalf("no retreat and a raised approach: want an error naming the retreat field, got %v", err)
	}

	cfg.ServingRetreatRelativePose = &RelativePose{Y: -155, Z: 4.3}
	if _, _, err := cfg.Validate("path"); err != nil {
		t.Fatalf("retreat level with the grab: %v", err)
	}

	cfg.ServingRetreatRelativePose = &RelativePose{Y: -155, Z: 10}
	if _, _, err := cfg.Validate("path"); err == nil || !strings.Contains(err.Error(), "serving_retreat_relative_pose.z (10.0)") {
		t.Fatalf("retreat above the grab: want an error, got %v", err)
	}

	base := validBaseConfig()
	base.ServingGrabRelativePose = &RelativePose{Y: 20, Z: 4}
	base.ServingApproachRelativePose = &RelativePose{Y: -155, Z: 25}
	if _, _, err := base.Validate("path"); err != nil {
		t.Fatalf("mug drinks off: a raised approach needs no retreat: %v", err)
	}
}
