package coffee

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/golang/geo/r3"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"

	"beanjamin/coffee/geom"
)

const (
	servingAreaFrameName       = "serving-area"
	servingAreaOriginFrameName = "serving-area_origin"

	servingAreaShieldFrameName = "serving-area-shield"

	dirtyContainerAreaFrameName       = "dirty-container-area"
	dirtyContainerAreaOriginFrameName = "dirty-container-area_origin"
	dirtyContainerAreaShieldFrameName = "dirty-container-area-shield"

	shelfTileSpacingMm = 120.0
	shelfTileMarginMm  = 60.0
	shelfDropZOffsetMm = 30.0

	servingSlotFile        = "serving-area-slot"
	dirtyContainerSlotFile = "dirty-container-area-slot"
)

type placementArea struct {
	frame             string
	originFrame       string
	shieldFrame       string
	surfaceCollisions []AllowedCollision
	slots             *servingSlotStore
}

func (s *beanjaminCoffee) servingArea() placementArea {
	return placementArea{
		frame:             servingAreaFrameName,
		originFrame:       servingAreaOriginFrameName,
		shieldFrame:       servingAreaShieldFrameName,
		surfaceCollisions: heldItemServingAreaCollisions,
		slots:             s.servingSlot,
	}
}

func (s *beanjaminCoffee) dirtyContainerArea() placementArea {
	return placementArea{
		frame:             dirtyContainerAreaFrameName,
		originFrame:       dirtyContainerAreaOriginFrameName,
		shieldFrame:       dirtyContainerAreaShieldFrameName,
		surfaceCollisions: heldItemDirtyContainerAreaCollisions,
		slots:             s.dirtyContainerSlot,
	}
}

func (s *beanjaminCoffee) emptyCupArea() placementArea {
	fs := s.scene().fs
	if fs.Frame(dirtyContainerAreaFrameName) != nil || fs.Frame(dirtyContainerAreaOriginFrameName) != nil {
		return s.dirtyContainerArea()
	}
	return s.servingArea()
}

type servingSlotStore struct {
	mu    sync.Mutex
	next  uint64
	label string
	path  string
}

func newServingSlotStore(logger logging.Logger, label, file string) *servingSlotStore {
	st := &servingSlotStore{label: label}

	dir := os.Getenv("VIAM_MODULE_DATA")
	if dir == "" {
		logger.Warnf("%s: VIAM_MODULE_DATA is unset — the slot counter will be kept in "+
			"memory only and restart at slot 1 after a reconfigure", label)
		return st
	}
	st.path = filepath.Join(dir, file)

	raw, err := os.ReadFile(st.path)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warnf("%s: reading %s: %v — starting at slot 1", label, st.path, err)
		}
		return st
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		logger.Warnf("%s: %s holds %q, which is not a slot counter: %v — starting at slot 1",
			label, st.path, string(raw), err)
		return st
	}

	st.next = n
	logger.Infof("%s: resuming slot counter at %d (loaded from %s)", label, n, st.path)
	return st
}

func (st *servingSlotStore) get() uint64 {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.next
}

func (st *servingSlotStore) set(logger logging.Logger, next uint64) {
	st.mu.Lock()
	st.next = next
	path := st.path
	st.mu.Unlock()

	if path == "" {
		return
	}
	if err := os.WriteFile(path, []byte(strconv.FormatUint(next, 10)), 0o644); err != nil {
		logger.Warnf("%s: persisting slot counter to %s: %v", st.label, path, err)
	}
}

// areaGeometry returns the world-frame center pose and box dimensions of the
// area's obstacle. Looks for a Box geometry under area.frame first, then under
// area.originFrame (RDK creates both frames for any part with a collision body
// — only one of them typically carries the geometry, so we try each). Non-Box
// geometries return an error.
func (s *beanjaminCoffee) areaGeometry(area placementArea) (spatialmath.Pose, r3.Vector, error) {
	logger := s.activeOrderLogger()
	sc := s.scene()
	fs := sc.fs
	fsInputs := placement{inputs: sc.inputs}.fullInputs(fs)

	var (
		frameName string
		geos      []spatialmath.Geometry
		anyFound  bool
	)
	for _, name := range []string{area.frame, area.originFrame} {
		frame := fs.Frame(name)
		if frame == nil {
			continue
		}
		anyFound = true
		gif, gErr := frame.Geometries([]referenceframe.Input{})
		if gErr != nil {
			logger.Debugf("shelf placement: frame %q has no geometries (%v); trying next", name, gErr)
			continue
		}
		if g := gif.Geometries(); len(g) > 0 {
			frameName = name
			geos = g
			break
		}
		logger.Debugf("shelf placement: frame %q exists but carries no geometry; trying next", name)
	}
	if !anyFound {
		return nil, r3.Vector{}, fmt.Errorf("frame %q (or %q) not found in framesystem", area.frame, area.originFrame)
	}
	if len(geos) == 0 {
		return nil, r3.Vector{}, fmt.Errorf("neither frame %q nor %q carries a geometry", area.frame, area.originFrame)
	}

	// Transform geometry to world coordinates via the framesystem so the
	// parent-to-world transform is applied correctly. Mirrors the pattern in
	// lockFilterFrame — composing the geometry's local pose on top of
	// frame.Pose() would double-count the origin offset for tail-geometry
	// frames.
	worldGifTF, err := fs.Transform(
		fsInputs.ToLinearInputs(),
		referenceframe.NewGeometriesInFrame(frameName, geos),
		referenceframe.World,
	)
	if err != nil {
		return nil, r3.Vector{}, fmt.Errorf("transform %q geometry to world: %w", frameName, err)
	}
	worldGeos := worldGifTF.(*referenceframe.GeometriesInFrame).Geometries()
	if len(worldGeos) == 0 {
		return nil, r3.Vector{}, fmt.Errorf("no world geometry after transform of %q", frameName)
	}
	worldGeom := worldGeos[0]

	proto := worldGeom.ToProtobuf()
	box := proto.GetBox()
	if box == nil || box.DimsMm == nil {
		return nil, r3.Vector{}, fmt.Errorf("frame %q geometry is not a Box", frameName)
	}
	dims := r3.Vector{X: box.DimsMm.X, Y: box.DimsMm.Y, Z: box.DimsMm.Z}
	return worldGeom.Pose(), dims, nil
}

func (s *beanjaminCoffee) areaSlots(area placementArea) ([]r3.Vector, float64, error) {
	logger := s.activeOrderLogger()
	shelfWorldPose, dimsMm, err := s.areaGeometry(area)
	if err != nil {
		return nil, 0, fmt.Errorf("shelf placement: %w", err)
	}

	tiles := geom.ShelfTileCenters(shelfWorldPose, dimsMm, shelfTileSpacingMm, shelfTileMarginMm)
	if len(tiles) == 0 {
		return nil, 0, fmt.Errorf("shelf placement: %s dimensions %v leave no room for slots (margin=%.0fmm, spacing=%.0fmm)",
			area.frame, dimsMm, shelfTileMarginMm, shelfTileSpacingMm)
	}

	shelfTopZ := shelfWorldPose.Point().Z + dimsMm.Z/2
	logger.Infof("shelf placement: %s at %v, dims %v, %d slot(s) (top Z=%.1fmm)",
		area.frame, shelfWorldPose.Point(), dimsMm, len(tiles), shelfTopZ)
	return tiles, shelfTopZ, nil
}

func (s *beanjaminCoffee) servingAreaDropZOffset() float64 {
	if half, ok := s.scene().heldItemHalfHeightMm(); ok {
		return half
	}
	return shelfDropZOffsetMm
}
