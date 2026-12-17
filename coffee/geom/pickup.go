// Package geom holds the coffee service's pure spatial math: merging and
// ranking detected pickup centroids, composing configured offsets onto them,
// lifting camera-frame detections into world frame, modeling held containers
// as boxes, laying out served-shelf slots, and finding the static surface a
// detected container rests on. Nothing here holds service state.
package geom

import (
	"fmt"
	"math"
	"sort"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

// Candidate is one detected item: its world-frame grasp centroid plus the
// world-frame detected geometry (nil when geometry is unavailable). The geometry
// rides alongside the centroid so the held-item tracker can attach the detected
// shape to the gripper after a successful grab.
type Candidate struct {
	Centroid r3.Vector
	Geom     spatialmath.Geometry
}

// MergeNearbyCentroids clusters centroids that fall within mm of an existing
// cluster's running mean and returns one centroid per cluster: the mean of its
// members. First-seen order determines cluster assignment. Input is not mutated.
// mm <= 0 disables merging and returns a copy.
func MergeNearbyCentroids(centroids []r3.Vector, mm float64) []r3.Vector {
	if mm <= 0 || len(centroids) <= 1 {
		return append([]r3.Vector(nil), centroids...)
	}
	type cluster struct {
		sum   r3.Vector
		count float64
	}
	var clusters []cluster
	for _, c := range centroids {
		merged := false
		for i := range clusters {
			mean := clusters[i].sum.Mul(1 / clusters[i].count)
			if c.Sub(mean).Norm() < mm {
				clusters[i].sum = clusters[i].sum.Add(c)
				clusters[i].count++
				merged = true
				break
			}
		}
		if !merged {
			clusters = append(clusters, cluster{sum: c, count: 1})
		}
	}
	out := make([]r3.Vector, len(clusters))
	for i, cl := range clusters {
		out[i] = cl.sum.Mul(1 / cl.count)
	}
	return out
}

// RankCentroidsByProximity returns centroids sorted by distance to reference
// ascending (closest first). reference is the gripper's world-frame position, so
// the item nearest the gripper is grabbed first. The returned slice is a new
// allocation; the input is not mutated. Ties keep their original relative order
// (stable sort).
func RankCentroidsByProximity(centroids []r3.Vector, reference r3.Vector) []r3.Vector {
	ranked := append([]r3.Vector(nil), centroids...)
	sort.SliceStable(ranked, func(i, j int) bool {
		return ranked[i].Sub(reference).Norm() < ranked[j].Sub(reference).Norm()
	})
	return ranked
}

// PoseRelativeTo builds a world-frame target pose by composing a relative
// pose (translation + orientation) onto a world point with identity
// orientation, so the relative translation is applied in world axes. The point
// is whatever the target is anchored to at runtime — a detected cup, glass or
// milk-bottle centroid, a serving-shelf slot, the fridge-door handle — and the
// relative pose is a configured offset from it (e.g. cup_grab_relative_pose),
// not an absolute world-frame pose.
func PoseRelativeTo(pointWorld r3.Vector, relative spatialmath.Pose) spatialmath.Pose {
	anchor := spatialmath.NewPoseFromPoint(pointWorld)
	return spatialmath.Compose(anchor, relative)
}

// CameraToWorldPose resolves the camera frame's pose in the world frame at the
// given inputs. Composing it onto a camera-frame pose lifts that pose into world
// coordinates — the vision service reports object geometry and point clouds in
// the camera frame, so everything an observation produces goes through it.
func CameraToWorldPose(
	fs *referenceframe.FrameSystem,
	fsInputs referenceframe.FrameSystemInputs,
	cameraFrame string,
) (spatialmath.Pose, error) {
	pif := referenceframe.NewPoseInFrame(cameraFrame, spatialmath.NewZeroPose())
	tf, err := fs.Transform(fsInputs.ToLinearInputs(), pif, referenceframe.World)
	if err != nil {
		return nil, fmt.Errorf("transform %q to world: %w", cameraFrame, err)
	}
	return tf.(*referenceframe.PoseInFrame).Pose(), nil
}

// ContainerBox builds the held-item geometry from the configured container
// size (cup_dimensions / glass_dimensions, as box extents): an upright box of
// that size, centered on the grasp centroid — the point the gripper is sent to —
// and turned yawRad about world Z. Modeling a known-size container around its
// grasp point avoids a center skewed by a point cloud that only captured part of
// the container. Passing the grab's GraspYaw lines the box up with the gripper
// rather than the world axes, so the held box sits the same way in the jaws
// whatever direction the grab comes from. label is set on the box.
func ContainerBox(centroid, dims r3.Vector, yawRad float64, label string) (spatialmath.Geometry, error) {
	pose := spatialmath.NewPose(centroid, &spatialmath.OrientationVector{OZ: 1, Theta: yawRad})
	box, err := spatialmath.NewBox(pose, dims, label)
	if err != nil {
		return nil, fmt.Errorf("new %s bounding box: %w", label, err)
	}
	return box, nil
}

// mugBodyBoxes is how many boxes make up a mug's round body. Box-box collision
// checks are exact, unlike the RDK's Cylinder (v1.18), which misses an
// obstacle's edge pushed a few millimeters into the middle of one of its faces;
// replace the boxes with a Cylinder once that is fixed.
const mugBodyBoxes = 6

// MugGeometries models a mug for collision checks as an upright round body and
// a handle. The body is mugBodyBoxes boxes, each as long as the mug is wide and
// diameter × tan(90°/mugBodyBoxes) across, turned evenly about the mug's axis:
// together they cover the round mug and stick out past it by at most 1.4 mm for
// an 80 mm mug, where a single box's corners would stick out 17 mm. The handle
// is a box as tall as the body, handleWidthMm along the grab heading and
// handleDepthMm out to the left. The robot grips a mug with its left jaw through
// the handle's loop, so the handle sticks out to the arm's left: the grab
// heading (yawRad, the grab's GraspYaw) turned 90 degrees counter-clockwise seen
// from above. It sits flush against the body's left side. Returns the body
// boxes, labeled label, label + "-body-1" and so on, then the handle, labeled
// label + "-handle".
func MugGeometries(centroid, bodyDims r3.Vector, handleDepthMm, handleWidthMm, yawRad float64, label string) ([]spatialmath.Geometry, error) {
	step := math.Pi / mugBodyBoxes
	slatDims := r3.Vector{X: bodyDims.X, Y: bodyDims.X * math.Tan(step/2), Z: bodyDims.Z}
	geoms := make([]spatialmath.Geometry, 0, mugBodyBoxes+1)
	for i := range mugBodyBoxes {
		slatLabel := label
		if i > 0 {
			slatLabel = fmt.Sprintf("%s-body-%d", label, i)
		}
		slat, err := ContainerBox(centroid, slatDims, yawRad+float64(i)*step, slatLabel)
		if err != nil {
			return nil, err
		}
		geoms = append(geoms, slat)
	}
	offset := bodyDims.Y/2 + handleDepthMm/2
	handleCenter := centroid.Add(r3.Vector{X: -math.Sin(yawRad) * offset, Y: math.Cos(yawRad) * offset})
	handleDims := r3.Vector{X: handleWidthMm, Y: handleDepthMm, Z: bodyDims.Z}
	handle, err := ContainerBox(handleCenter, handleDims, yawRad, label+"-handle")
	if err != nil {
		return nil, err
	}
	return append(geoms, handle), nil
}

const graspHeadingMinHorizontal = 0.1

// GraspYaw returns the heading, in radians about world Z, that a grasp at the
// given orientation approaches from: its tool +Z axis projected onto the
// horizontal plane. A top-down grasp has no approach heading, so its tool +X
// stands in.
func GraspYaw(grasp spatialmath.Orientation) float64 {
	rot := spatialmath.NewPoseFromOrientation(grasp)
	for _, axis := range []r3.Vector{{Z: 1}, {X: 1}} {
		dir := spatialmath.Compose(rot, spatialmath.NewPoseFromPoint(axis)).Point()
		if math.Hypot(dir.X, dir.Y) >= graspHeadingMinHorizontal {
			return math.Atan2(dir.Y, dir.X)
		}
	}
	return 0
}

// HeadingAligned returns container — an orientation expressed in gripper
// coordinates whose +Z is the container's vertical axis — turned about that axis
// so its +X points along the tool's approach heading: the tool +Z axis projected
// onto the plane square to the container axis, or tool +X for a grasp along the
// container axis, as GraspYaw reads it. A gripper pointing along the container
// frame's +X then reads theta 0, whatever the box was built turned to.
func HeadingAligned(container spatialmath.Orientation) spatialmath.Orientation {
	rot := spatialmath.NewPoseFromOrientation(container)
	up := spatialmath.Compose(rot, spatialmath.NewPoseFromPoint(r3.Vector{Z: 1})).Point()
	x := spatialmath.Compose(rot, spatialmath.NewPoseFromPoint(r3.Vector{X: 1})).Point()
	for _, axis := range []r3.Vector{{Z: 1}, {X: 1}} {
		heading := axis.Sub(up.Mul(axis.Dot(up)))
		if heading.Norm() >= graspHeadingMinHorizontal {
			turn := math.Atan2(x.Cross(heading).Dot(up), x.Dot(heading))
			spin := spatialmath.NewPoseFromOrientation(&spatialmath.OrientationVector{OZ: 1, Theta: turn})
			return spatialmath.Compose(rot, spin).Orientation()
		}
	}
	return container
}

// Centroids extracts the world-frame centroids from a slice of candidates,
// preserving order. Used to feed the centroid-only merge/rank helpers.
func Centroids(candidates []Candidate) []r3.Vector {
	out := make([]r3.Vector, len(candidates))
	for i, c := range candidates {
		out[i] = c.Centroid
	}
	return out
}

// ContainerCandidates pairs each centroid with a container box of the given
// size centered on it and turned yawRad about world Z (ContainerBox). The box
// must be built on the centroid the gripper is sent to — not on any single
// detection behind a merged centroid — so the held item lands at the same
// grip-point offset on every grab. label is set on each box.
func ContainerCandidates(centroids []r3.Vector, dims r3.Vector, yawRad float64, label string) ([]Candidate, error) {
	out := make([]Candidate, len(centroids))
	for i, c := range centroids {
		box, err := ContainerBox(c, dims, yawRad, label)
		if err != nil {
			return nil, err
		}
		out[i] = Candidate{Centroid: c, Geom: box}
	}
	return out, nil
}

// HangingMugRollRad is how far a mug hanging on a rack hook is turned from
// standing upright, about the grab heading: a quarter turn counter-clockwise
// seen from the arm's side looking along the heading (right-handed about it),
// which takes the handle from the arm's left to straight up and the mouth from
// up to the arm's right. It is the same quarter turn that rolls today's shelf
// grasp (left jaw through the handle) so the top jaw passes through the handle.
const HangingMugRollRad = math.Pi / 2

// RollAboutHeading turns geometries rollRad about the horizontal line through
// pivot along the heading yawRad (radians about world Z), right-handed about
// the heading. It lays a model built upright for a level grab on its side, the
// way the claws roll about their approach axis.
func RollAboutHeading(geoms []spatialmath.Geometry, pivot r3.Vector, yawRad, rollRad float64) []spatialmath.Geometry {
	axis := r3.Vector{X: math.Cos(yawRad), Y: math.Sin(yawRad)}
	roll := spatialmath.NewPose(r3.Vector{}, &spatialmath.R4AA{Theta: rollRad, RX: axis.X, RY: axis.Y})
	about := spatialmath.Compose(
		spatialmath.NewPoseFromPoint(pivot),
		spatialmath.Compose(roll, spatialmath.NewPoseFromPoint(pivot.Mul(-1))),
	)
	out := make([]spatialmath.Geometry, len(geoms))
	for i, g := range geoms {
		out[i] = g.Transform(about)
	}
	return out
}

// HangingMugGeometries models a mug hanging on a rack hook: MugGeometries'
// upright mug rolled HangingMugRollRad about the grab heading through its
// center, so its axis lies level across the heading, the handle points up and
// the mouth to the arm's right.
func HangingMugGeometries(centroid, bodyDims r3.Vector, handleDepthMm, handleWidthMm, yawRad float64, label string) ([]spatialmath.Geometry, error) {
	upright, err := MugGeometries(centroid, bodyDims, handleDepthMm, handleWidthMm, yawRad, label)
	if err != nil {
		return nil, err
	}
	return RollAboutHeading(upright, centroid, yawRad, HangingMugRollRad), nil
}

// UnhookRetreat returns the world points a grasp backs out through to lift a
// mug's handle off a rack hook, from the grab point with the grab heading
// yawRad (radians about world Z): straight up liftMm; then outMm in a straight
// line angled outDeg above horizontal, back toward the arm (against the
// heading); then level and straight back until it stands backMm behind the
// grab point along the heading. The last point is left out when the angled leg
// already ends at least backMm back.
func UnhookRetreat(grab r3.Vector, yawRad, liftMm, outMm, outDeg, backMm float64) []r3.Vector {
	back := r3.Vector{X: -math.Cos(yawRad), Y: -math.Sin(yawRad)}
	outRad := outDeg * math.Pi / 180
	lifted := grab.Add(r3.Vector{Z: liftMm})
	outBack := outMm * math.Cos(outRad)
	out := lifted.Add(back.Mul(outBack)).Add(r3.Vector{Z: outMm * math.Sin(outRad)})
	points := []r3.Vector{lifted, out}
	if rest := backMm - outBack; rest > 0 {
		points = append(points, out.Add(back.Mul(rest)))
	}
	return points
}
