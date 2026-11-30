package main

import (
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Subdirectories `viam data export binary` creates under its --destination.
const (
	exportDataDir     = "data"
	exportMetadataDir = "metadata"
)

const exportSubdir = ".export"

const (
	planMimeType  = "application/json"
	videoMimeType = "video/mp4"
)

var planTagPrefixes = []string{"step_", "motion_", "planning_"}

var planStampPattern = regexp.MustCompile(`^\d{8}_\d{6}\.\d{3}`)

type orderFile struct {
	rel   string
	stamp string
	name  string
}

func runFetchOrder(args []string) error {
	flagSet := flag.NewFlagSet("fetch-order", flag.ExitOnError)
	out := flagSet.String("out", ".", "Parent directory to create the <order-id> directory in")
	from := flagSet.String("from", "", "Reorganize an existing `viam data export` destination instead of downloading")
	viamBin := flagSet.String("viam", "viam", "Path to the viam CLI binary")
	withVideo := flagSet.Bool("with-video", false,
		"Also download the order's camera clips (~130MB of mp4)")
	timeout := flagSet.Int("timeout", 0, "Seconds to allow the export (0 leaves the viam CLI default)")

	if err := flagSet.Parse(args); err != nil {
		return err
	}
	orderID := flagSet.Arg(0)
	if orderID == "" {
		return fmt.Errorf("usage: beanjamin-cli fetch-order [flags] <order-id>")
	}

	orderDir := filepath.Join(*out, orderID)
	orderDirExisted := isDir(orderDir)
	if err := os.MkdirAll(orderDir, 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", orderDir, err)
	}

	exportDir := *from
	ownExportDir := ""
	if exportDir == "" {
		exportDir = filepath.Join(orderDir, exportSubdir)
		ownExportDir = exportDir
		if err := os.MkdirAll(exportDir, 0o755); err != nil {
			return fmt.Errorf("creating %s: %w", exportDir, err)
		}
	}
	move := ownExportDir != ""

	written := 0
	defer func() {
		if written > 0 {
			return
		}
		if ownExportDir != "" {
			if err := removeIfNoFiles(ownExportDir); err != nil {
				fmt.Fprintf(os.Stderr, "warning: removing %s: %v\n", ownExportDir, err)
			}
		}
		if !orderDirExisted {
			// Fails harmlessly if the user had put anything in here.
			os.Remove(orderDir) //nolint:errcheck
		}
	}()

	if ownExportDir != "" {
		if err := exportOrder(*viamBin, exportDir, orderID, *withVideo, *timeout); err != nil {
			return err
		}
	}

	dataRoot, err := exportDataRoot(exportDir)
	if err != nil {
		return err
	}
	files, err := collectOrderFiles(dataRoot, orderID)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no data found for order %s in %s", orderID, dataRoot)
	}

	if written, err = writeOrderFiles(dataRoot, orderDir, files, move); err != nil {
		return err
	}
	if move {
		if err := os.RemoveAll(exportDir); err != nil {
			return fmt.Errorf("removing %s: %w", exportDir, err)
		}
	}
	fmt.Printf("wrote %d file(s) to %s\n", written, orderDir)
	return nil
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// removeIfNoFiles removes dir when its tree holds no files. A tree that holds a
// partial download is kept: the viam CLI skips what it already has on a retry.
func removeIfNoFiles(dir string) error {
	if mayHoldFiles(dir) {
		return nil
	}
	return os.RemoveAll(dir)
}

func mayHoldFiles(dir string) bool {
	found := false
	walkErr := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found || walkErr != nil
}

func exportMimeTypes(withVideo bool) []string {
	if withVideo {
		return []string{planMimeType, videoMimeType}
	}
	return []string{planMimeType}
}

func exportOrder(viamBin, destination, orderID string, withVideo bool, timeoutSec int) error {
	args := []string{"data", "export", "binary", "filter", "--destination", destination, "--tags", orderID}
	for _, mimeType := range exportMimeTypes(withVideo) {
		args = append(args, "--mime-types", mimeType)
	}
	if timeoutSec > 0 {
		args = append(args, "--timeout", strconv.Itoa(timeoutSec))
	}
	cmd := exec.Command(viamBin, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s data export binary filter --tags %s: %w", viamBin, orderID, err)
	}
	return nil
}

func exportDataRoot(exportDir string) (string, error) {
	dataRoot := filepath.Join(exportDir, exportDataDir)
	if info, err := os.Stat(dataRoot); err == nil && info.IsDir() {
		return dataRoot, nil
	}
	info, err := os.Stat(exportDir)
	if err != nil {
		return "", fmt.Errorf("reading export directory: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", exportDir)
	}
	return exportDir, nil
}

func collectOrderFiles(dataRoot, orderID string) ([]orderFile, error) {
	var files []orderFile
	err := filepath.WalkDir(dataRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == exportMetadataDir && path != dataRoot {
				return fs.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dataRoot, path)
		if err != nil {
			return err
		}
		if !strings.EqualFold(filepath.Ext(rel), ".json") {
			files = append(files, orderFile{rel: rel, name: filepath.Base(rel)})
			return nil
		}
		name, stamp := flattenPlanName(rel, orderID)
		files = append(files, orderFile{rel: rel, stamp: stamp, name: name})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walking %s: %w", dataRoot, err)
	}
	sort.Slice(files, func(i, j int) bool { return executedBefore(files[i], files[j]) })
	return files, nil
}

func executedBefore(a, b orderFile) bool {
	if aStamped, bStamped := a.stamp != "", b.stamp != ""; aStamped != bStamped {
		return aStamped
	}
	if a.stamp != b.stamp {
		return a.stamp < b.stamp
	}
	if placeInChunkA, placeInChunkB := filepath.Base(a.rel), filepath.Base(b.rel); placeInChunkA != placeInChunkB {
		return placeInChunkA < placeInChunkB
	}
	return a.rel < b.rel
}

func flattenPlanName(rel, orderID string) (name, stamp string) {
	dir, base := filepath.Split(filepath.ToSlash(rel))
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	var fields []string
	if stamp = planStampPattern.FindString(stem); stamp != "" {
		fields = append(fields, stamp)
		stem = strings.TrimPrefix(stem, stamp)
	}
	for segment := range strings.SplitSeq(strings.Trim(dir, "/"), "/") {
		value, isTag := strings.CutPrefix(segment, "tag=")
		if !isTag || value == orderID {
			continue
		}
		for _, prefix := range planTagPrefixes {
			if trimmed, found := strings.CutPrefix(value, prefix); found {
				value = trimmed
				break
			}
		}
		fields = appendField(fields, value)
	}
	fields = appendField(fields, strings.Trim(stem, "_"))
	if len(fields) == 0 {
		return base, ""
	}
	return strings.Join(fields, "-") + ext, stamp
}

func appendField(fields []string, value string) []string {
	if value == "" {
		return fields
	}
	if slices.Contains(fields, value) {
		return fields
	}
	return append(fields, value)
}

func writeOrderFiles(dataRoot, orderDir string, files []orderFile, move bool) (int, error) {
	width := max(len(fmt.Sprint(len(files))), 3)
	taken := make(map[string]bool, len(files))
	seq := 0
	for _, file := range files {
		name := file.name
		if file.stamp != "" {
			seq++
			name = fmt.Sprintf("%0*d-%s", width, seq, name)
		}
		name = uniqueName(taken, name)
		taken[name] = true
		if err := placeFile(filepath.Join(dataRoot, file.rel), filepath.Join(orderDir, name), move); err != nil {
			return 0, err
		}
	}
	return len(files), nil
}

func uniqueName(taken map[string]bool, name string) string {
	if !taken[name] {
		return name
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for n := 2; ; n++ {
		candidate := fmt.Sprintf("%s-%d%s", stem, n, ext)
		if !taken[candidate] {
			return candidate
		}
	}
}

func placeFile(src, dst string, move bool) error {
	if move {
		if err := os.Rename(src, dst); err == nil {
			return nil
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("opening %s: %w", src, err)
	}
	defer in.Close() //nolint:errcheck // read-only

	outFile, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("creating %s: %w", dst, err)
	}
	if _, err := io.Copy(outFile, in); err != nil {
		outFile.Close() //nolint:errcheck // the copy error is what matters
		return fmt.Errorf("writing %s: %w", dst, err)
	}
	if err := outFile.Close(); err != nil {
		return fmt.Errorf("closing %s: %w", dst, err)
	}
	return nil
}
