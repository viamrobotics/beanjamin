package geom

import (
	"math"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/spatialmath"
)

// RackGrabs returns the grab pose of every hook of a rack of rows × perRow
// hooks, in the rack's frame, whose -X faces the arm: first is the grab of the
// top-left mug as seen from the arm, each next hook of a row spacingMm further
// along -Y (to the arm's right), each next row rowDropMm lower. Hooks are listed
// row by row, top row first, left to right.
func RackGrabs(first spatialmath.Pose, rows, perRow int, spacingMm, rowDropMm float64) []spatialmath.Pose {
	grabs := make([]spatialmath.Pose, 0, rows*perRow)
	for r := range rows {
		for c := range perRow {
			step := r3.Vector{Y: -float64(c) * spacingMm, Z: -float64(r) * rowDropMm}
			grabs = append(grabs, spatialmath.NewPose(first.Point().Add(step), first.Orientation()))
		}
	}
	return grabs
}

// UnhookRetreat returns the points, in the rack's frame (-X toward the arm), a
// grasp backs out through to lift a mug's handle off its hook: straight up
// liftMm; then outMm in a straight line angled outDeg above horizontal, toward
// the arm; then level until it stands backMm in front of grab. The last point is
// left out when the angled leg already ends at least backMm in front.
func UnhookRetreat(grab r3.Vector, liftMm, outMm, outDeg, backMm float64) []r3.Vector {
	outRad := outDeg * math.Pi / 180
	lifted := grab.Add(r3.Vector{Z: liftMm})
	outBack := outMm * math.Cos(outRad)
	out := lifted.Add(r3.Vector{X: -outBack, Z: outMm * math.Sin(outRad)})
	points := []r3.Vector{lifted, out}
	if rest := backMm - outBack; rest > 0 {
		points = append(points, out.Add(r3.Vector{X: -rest}))
	}
	return points
}
