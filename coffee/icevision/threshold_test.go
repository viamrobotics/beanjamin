package icevision

import (
	"fmt"
	"testing"
)

func TestIceMinContrastSeparatesFixturesAcrossBrightness(t *testing.T) {
	b := Params{}.Band()
	scales := []float64{0.5, 0.75, 1.0, 1.25, 1.5, 1.8}
	for _, tc := range []struct {
		fixture       string
		surfaceInBand bool
	}{
		{"fill_0.jpg", false},
		{"fill_30.jpg", false},
		{"fill_80.jpg", false},
		{"fill_100.jpg", false},
		{"rim379_empty.jpg", false},
		{"rim379_passed.jpg", false},
		{"fill_40.jpg", true},
	} {
		img := loadFixture(t, tc.fixture)
		for _, scale := range scales {
			t.Run(fmt.Sprintf("%s at %.2fx", tc.fixture, scale), func(t *testing.T) {
				rows, err := rowBrightness(scaleLuminance(img, scale), b)
				if err != nil {
					t.Fatalf("rowBrightness: %v", err)
				}
				step, idx := contrastStep(rows, b.Window)
				if tc.surfaceInBand {
					if idx < 0 || step <= defaultIceMinContrast {
						t.Errorf("ice step %.1f at idx %d, want above min contrast %.1f", step, idx, defaultIceMinContrast)
					}
					return
				}
				if idx >= 0 && step >= defaultIceMinContrast {
					t.Errorf("empty-glass false step %.1f, want below min contrast %.1f", step, defaultIceMinContrast)
				}
			})
		}
	}
}
