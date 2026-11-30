package customerdetector

import (
	"image"
	"image/draw"
	"math"
)

const targetMeanLuma = 128.0

const (
	minGamma = 0.3
	maxGamma = 3.0
)

const gammaEpsilon = 0.02

func normalizeBrightness(img image.Image) (image.Image, bool) {
	b := img.Bounds()
	if b.Empty() {
		return img, false
	}
	src, ok := img.(*image.RGBA)
	if !ok || src.Rect.Min != (image.Point{}) {
		rgba := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Src)
		src = rgba
	}

	var hist [3][256]float64
	for y := 0; y < src.Rect.Dy(); y++ {
		row := src.Pix[y*src.Stride : y*src.Stride+src.Rect.Dx()*4]
		for x := 0; x < len(row); x += 4 {
			hist[0][row[x]]++
			hist[1][row[x+1]]++
			hist[2][row[x+2]]++
		}
	}
	pixels := float64(src.Rect.Dx() * src.Rect.Dy())
	weights := [3]float64{0.299, 0.587, 0.114}
	meanAfter := func(gamma float64) float64 {
		lut := gammaLUT(gamma)
		var mean float64
		for c := range hist {
			for v, n := range hist[c] {
				mean += weights[c] * n * float64(lut[v])
			}
		}
		return mean / pixels
	}

	if before := meanAfter(1); before < 1 || before > 254 {
		return img, false
	}

	lo, hi := minGamma, maxGamma
	for i := 0; i < 24; i++ {
		mid := (lo + hi) / 2
		if meanAfter(mid) > targetMeanLuma {
			lo = mid
		} else {
			hi = mid
		}
	}
	gamma := (lo + hi) / 2
	if math.Abs(gamma-1) < gammaEpsilon {
		return img, false
	}

	lut := gammaLUT(gamma)
	dst := image.NewRGBA(src.Rect)
	for y := 0; y < src.Rect.Dy(); y++ {
		in := src.Pix[y*src.Stride : y*src.Stride+src.Rect.Dx()*4]
		out := dst.Pix[y*dst.Stride : y*dst.Stride+dst.Rect.Dx()*4]
		for x := 0; x < len(in); x += 4 {
			out[x], out[x+1], out[x+2], out[x+3] = lut[in[x]], lut[in[x+1]], lut[in[x+2]], in[x+3]
		}
	}
	return dst, true
}

func gammaLUT(gamma float64) [256]uint8 {
	var lut [256]uint8
	for v := range lut {
		lut[v] = uint8(math.Round(255 * math.Pow(float64(v)/255, gamma)))
	}
	return lut
}
