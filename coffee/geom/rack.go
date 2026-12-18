package geom

import (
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
// grasp backs out through to lift a mug's handle off its hook: one straight
// move upMm up and outMm toward the arm, then level until it stands backMm in
// front of grab. The level leg is left out when the first already reaches
// backMm.
func UnhookRetreat(grab r3.Vector, upMm, outMm, backMm float64) []r3.Vector {
	off := grab.Add(r3.Vector{X: -outMm, Z: upMm})
	points := []r3.Vector{off}
	if backMm > outMm {
		points = append(points, r3.Vector{X: grab.X - backMm, Y: off.Y, Z: off.Z})
	}
	return points
}
