package icevision

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

var (
	annotStop    = color.RGBA{255, 60, 60, 255}
	annotSurface = color.RGBA{120, 255, 120, 255}
	annotShadow  = color.RGBA{90, 210, 255, 255}
	annotEdge    = color.RGBA{190, 190, 190, 255}
	annotText    = color.RGBA{255, 255, 255, 255}
)

const annotLeftMargin = 20

const (
	labelLinesPerFrame   = 38
	headingLinesPerFrame = 30
)

func annotateFrame(b Band, m Measurement, caption string) (*image.RGBA, error) {
	stopRow := b.Y0 + b.Window
	_, _, _, lastRow := ScanBand(stopRow, b.Window, b.Y1)

	out := image.NewRGBA(m.Frame.Bounds())
	draw.Draw(out, m.Frame.Bounds(), m.Frame, m.Frame.Bounds().Min, draw.Src)
	an := &annotator{img: out, width: out.Bounds().Max.X}
	if err := an.loadFonts(out.Bounds().Max.Y); err != nil {
		return nil, err
	}

	an.drawBand(b, lastRow)
	an.drawRow(stopRow, annotStop, fmt.Sprintf("row %d  STOP ROW — the pin closes once the surface is ABOVE this", stopRow))
	if m.Contrast.Found {
		an.drawReading(b, m.Contrast.Row, annotSurface, rightOfBand,
			fmt.Sprintf("contrast step: row %d (step %.0f)", m.Contrast.Row, m.Contrast.Step))
	}
	if m.Shadow && m.Brightness.Found {
		an.drawReading(b, m.Brightness.Row, annotShadow, leftOfBand,
			fmt.Sprintf("brightness shadow: row %d (%.0f)", m.Brightness.Row, m.Brightness.Step))
	}
	if caption != "" {
		an.label(an.big, annotLeftMargin, 34, caption, annotText)
	}
	return out, nil
}

type annotator struct {
	img       *image.RGBA
	width     int
	face, big font.Face
}

func (a *annotator) loadFonts(height int) error {
	parsed, err := opentype.Parse(gobold.TTF)
	if err != nil {
		return fmt.Errorf("parsing the label font: %w", err)
	}
	for _, f := range []struct {
		dst           *font.Face
		linesPerFrame float64
	}{{&a.face, labelLinesPerFrame}, {&a.big, headingLinesPerFrame}} {
		face, err := opentype.NewFace(parsed, &opentype.FaceOptions{
			Size: float64(height) / f.linesPerFrame, DPI: 72, Hinting: font.HintingFull,
		})
		if err != nil {
			return fmt.Errorf("sizing the label font: %w", err)
		}
		*f.dst = face
	}
	return nil
}

func (a *annotator) drawBand(b Band, lastRow int) {
	a.tint(b.X0, b.Y0, b.X1, b.Y1, color.RGBA{60, 140, 255, 255}, 0.18)
	a.vline(b.X0, b.Y0, b.Y1, annotShadow, 2)
	a.vline(b.X1-2, b.Y0, b.Y1, annotShadow, 2)

	a.hline(b.Y0, 0, a.width, annotEdge, 1, dashed)
	a.label(a.face, annotLeftMargin, b.Y0-8, fmt.Sprintf("row %d  band top (stop row − window)", b.Y0), annotEdge)
	a.hline(lastRow, 0, a.width, annotEdge, 1, dashed)
	a.label(a.face, a.width*3/4, lastRow+20, fmt.Sprintf("row %d  lowest row the step can report", lastRow), annotEdge)
	a.hline(b.Y1, 0, a.width, annotEdge, 1, dashed)
	a.label(a.face, a.width*3/4, b.Y1-8, fmt.Sprintf("row %d  band bottom", b.Y1), annotEdge)
}

type readingSide int

const (
	rightOfBand readingSide = iota
	leftOfBand
)

func (a *annotator) drawRow(row int, c color.RGBA, text string) {
	a.hline(row, 0, a.width, c, 3, solid)
	a.label(a.big, annotLeftMargin, row-10, text, c)
}

func (a *annotator) drawReading(b Band, row int, c color.RGBA, s readingSide, text string) {
	a.hline(row, b.X0-30, b.X1+30, c, 3, solid)
	if s == leftOfBand {
		w := font.MeasureString(a.face, text).Ceil()
		a.label(a.face, b.X0-36-w, row+6, text, c)
		return
	}
	a.label(a.face, b.X1+36, row+6, text, c)
}

type stroke bool

const (
	solid  stroke = false
	dashed stroke = true
)

func (a *annotator) hline(y, x0, x1 int, c color.Color, thick int, s stroke) {
	for t := 0; t < thick; t++ {
		for x := x0; x < x1; x++ {
			if s == dashed && (x/10)%2 == 1 {
				continue
			}
			a.img.Set(x, y+t, c)
		}
	}
}

func (a *annotator) vline(x, y0, y1 int, c color.Color, thick int) {
	for t := 0; t < thick; t++ {
		for y := y0; y < y1; y++ {
			a.img.Set(x+t, y, c)
		}
	}
}

func (a *annotator) tint(x0, y0, x1, y1 int, c color.RGBA, alpha float64) {
	blend := func(o, n uint8) uint8 { return uint8(float64(o)*(1-alpha) + float64(n)*alpha) }
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			o := a.img.RGBAAt(x, y)
			a.img.SetRGBA(x, y, color.RGBA{blend(o.R, c.R), blend(o.G, c.G), blend(o.B, c.B), 255})
		}
	}
}

func (a *annotator) label(face font.Face, x, y int, text string, c color.Color) {
	if w := font.MeasureString(face, text).Ceil(); x+w > a.width-annotLeftMargin {
		x = max(annotLeftMargin, a.width-annotLeftMargin-w)
	}
	for _, off := range [][2]int{{1, 1}, {-1, 1}, {1, -1}, {-1, -1}, {2, 2}} {
		d := &font.Drawer{Dst: a.img, Src: image.NewUniform(color.Black), Face: face, Dot: fixed.P(x+off[0], y+off[1])}
		d.DrawString(text)
	}
	d := &font.Drawer{Dst: a.img, Src: image.NewUniform(c), Face: face, Dot: fixed.P(x, y)}
	d.DrawString(text)
}
