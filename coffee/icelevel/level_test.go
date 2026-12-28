package icelevel

import (
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

func fixture(t *testing.T, name string) image.Image {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	img, err := jpeg.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

type dimmed struct {
	image.Image
	gain float64
}

func (d dimmed) At(x, y int) color.Color {
	return color.Gray{Y: uint8(min(255, d.gain*float64(color.GrayModel.Convert(d.Image.At(x, y)).(color.Gray).Y)))}
}

func TestMeasureReadsTheRecordedOrders(t *testing.T) {
	for _, tc := range []struct {
		file     string
		min, max int
	}{
		{"empty.jpg", 380, 380},
		{"falling_ice.jpg", 380, 380}, // cubes in the air, almost none settled
		{"low.jpg", 420, 440},         // ends up about 50% full
		{"mid.jpg", 450, 470},         // ends up about 80% full
		{"high.jpg", 480, 500},        // ends up about 84% full
	} {
		for _, gain := range []float64{0.6, 1, 1.4} {
			got, err := Measure(dimmed{fixture(t, tc.file), gain})
			if err != nil {
				t.Errorf("%s at gain %v: %v", tc.file, gain, err)
				continue
			}
			if got < tc.min || got > tc.max {
				t.Errorf("%s at gain %v: ice at %d, want %d-%d", tc.file, gain, got, tc.min, tc.max)
			}
		}
	}
}

func TestMeasureRefusesAFrameFromElsewhere(t *testing.T) {
	for name, img := range map[string]image.Image{
		"claws not at the pulled flap": fixture(t, "flap_closed.jpg"),
		"black frame":                  image.NewGray(image.Rect(0, 0, 1280, 720)),
		"other resolution":             image.NewGray(image.Rect(0, 0, 640, 480)),
	} {
		if got, err := Measure(img); err == nil {
			t.Errorf("%s: read a level of %d, want an error", name, got)
		}
	}
}
