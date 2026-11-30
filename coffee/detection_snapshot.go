package coffee

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/viamrobotics/visualization/draw"
	"go.viam.com/rdk/pointcloud"
	"go.viam.com/rdk/referenceframe"
	"go.viam.com/rdk/spatialmath"
)

// detectionSnapshotPrefix is mandatory: the visualizer's drag-and-drop loader
// only accepts files whose name starts with it.
const detectionSnapshotPrefix = "visualization_snapshot"

const detectionBoxColor = "limegreen"

type detectionSnapshotItem struct {
	cloud pointcloud.PointCloud
	box   spatialmath.Geometry
}

func buildDetectionSnapshot(
	label string,
	fs *referenceframe.FrameSystem,
	fsInputs referenceframe.FrameSystemInputs,
	camToWorld spatialmath.Pose,
	items []detectionSnapshotItem,
) (*draw.Snapshot, error) {
	snapshot := draw.NewSnapshot()
	if _, err := snapshot.DrawFrameSystemGeometries(draw.DrawFrameSystemGeometriesOptions{
		FrameSystem: fs,
		Inputs:      fsInputs,
	}); err != nil {
		return nil, fmt.Errorf("draw frame system: %w", err)
	}

	for i, item := range items {
		name := fmt.Sprintf("%s_%d", label, i)
		if item.cloud != nil && item.cloud.Size() > 0 {
			if _, err := snapshot.DrawPointCloud(draw.DrawPointCloudOptions{
				Name:       name + "_cloud",
				Parent:     referenceframe.World,
				Pose:       camToWorld,
				PointCloud: item.cloud,
			}); err != nil {
				return nil, fmt.Errorf("draw %s point cloud: %w", name, err)
			}
		}
		if item.box == nil {
			continue
		}
		if _, err := snapshot.DrawGeometry(draw.DrawGeometryOptions{
			Name:     name,
			Parent:   referenceframe.World,
			Geometry: item.box,
			Color:    draw.ColorFromName(detectionBoxColor),
		}); err != nil {
			return nil, fmt.Errorf("draw %s bounding box: %w", name, err)
		}
	}
	return snapshot, nil
}

func (s *beanjaminCoffee) saveDetectionSnapshot(
	label string,
	fs *referenceframe.FrameSystem,
	fsInputs referenceframe.FrameSystemInputs,
	camToWorld spatialmath.Pose,
	items []detectionSnapshotItem,
) {
	logger := s.activeOrderLogger()
	dir := s.cfg.SaveMotionRequestsDir
	if dir == "" || len(items) == 0 {
		return
	}
	snapshot, err := buildDetectionSnapshot(label, fs, fsInputs, camToWorld, items)
	if err != nil {
		logger.Warnf("save %s detection snapshot: %v", label, err)
		return
	}
	data, err := snapshot.MarshalBinaryGzip()
	if err != nil {
		logger.Warnf("save %s detection snapshot: marshal: %v", label, err)
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		logger.Warnf("save %s detection snapshot: create dir: %v", label, err)
		return
	}
	filename := detectionSnapshotPath(dir, label, time.Now())
	if err := os.WriteFile(filename, data, 0o600); err != nil {
		logger.Warnf("save %s detection snapshot: %v", label, err)
		return
	}
	logger.Infof("saved %s detection snapshot (%d detection(s), %d bytes) to %s",
		label, len(items), len(data), filename)
}

func detectionSnapshotPath(dir, label string, at time.Time) string {
	stamp := strings.ReplaceAll(at.Format("20060102_150405.000"), ".", "_")
	return filepath.Join(dir, fmt.Sprintf("%s_%s_%s.pb.gz", detectionSnapshotPrefix, stamp, label))
}
