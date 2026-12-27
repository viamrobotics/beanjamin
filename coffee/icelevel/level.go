// Package icelevel reads how far the ice has piled up in the glass on the
// COSTWAY ice maker's tray, from one arm-camera frame taken while the claws
// hold the flap open (ice_lever_pulled).
//
// The camera is rolled 90° there, so the glass lies along the image: its base
// is at the left, its rim at the right, and the pile grows rightwards against
// the ice maker's dark recess.
package icelevel

import (
	"fmt"
	"image"
	"image/color"
	"slices"
)

// All rectangles are pixels of the 1280x720 color frame at Cappuccina's
// ice_lever_pulled pose; re-measure them if that pose or ice_deposit_place
// moves by more than a few millimetres.
var (
	frameSize = image.Pt(1280, 720)
	glassArea = image.Rect(380, 455, 540, 545)
	trayArea  = image.Rect(240, 620, 320, 700)
	darkArea  = image.Rect(400, 270, 540, 380)
)

const (
	// MinStopPx and MaxStopPx bound the levels worth stopping at. Left of the
	// first is the glass's own thick base; right of the second the pile is
	// seen through the rim and reads unreliably.
	MinStopPx = 400
	MaxStopPx = 480

	sliceWidth = 10

	// iceOverTray is how much brighter than the steel drip tray a slice must
	// be to count as ice. Over the recorded orders settled ice mostly reads
	// 1.3-1.7 times the tray, and empty glass or cubes falling through it
	// under 1.1.
	iceOverTray = 1.2
	// iceCoverage is the share of a slice that has to be that bright.
	iceCoverage = 0.75

	minTrayOverDark = 2.0
)

// Measure returns the image column the ice has reached: glassArea's left edge
// for a glass with no ice above its base, growing towards the rim. It fails
// when the frame does not show the ice maker from ice_lever_pulled.
func Measure(img image.Image) (int, error) {
	if size := img.Bounds().Size(); size != frameSize {
		return 0, fmt.Errorf("frame is %v, the ice level is calibrated for %v", size, frameSize)
	}
	tray, dark := mean(lumas(img, trayArea)), mean(lumas(img, darkArea))
	if tray < minTrayOverDark*dark || tray == 0 {
		return 0, fmt.Errorf("the ice maker is not where it should be in the frame (tray brightness %.0f, recess %.0f)", tray, dark)
	}
	reached := glassArea.Min.X
	for x := glassArea.Min.X; x < glassArea.Max.X; x += sliceWidth {
		slice := lumas(img, image.Rect(x, glassArea.Min.Y, x+sliceWidth, glassArea.Max.Y))
		slices.Sort(slice)
		if slice[int(float64(len(slice))*(1-iceCoverage))] < iceOverTray*tray {
			break
		}
		reached = x + sliceWidth
	}
	return reached, nil
}

func lumas(img image.Image, r image.Rectangle) []float64 {
	r = r.Add(img.Bounds().Min)
	out := make([]float64, 0, r.Dx()*r.Dy())
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			out = append(out, float64(color.GrayModel.Convert(img.At(x, y)).(color.Gray).Y))
		}
	}
	return out
}

func mean(vs []float64) float64 {
	var sum float64
	for _, v := range vs {
		sum += v
	}
	return sum / float64(len(vs))
}
