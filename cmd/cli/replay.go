package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.viam.com/rdk/logging"

	"beanjamin/coffee"
)

// recordingSuffix matches the file the coffee service saves for each order
// (coffee/recording.go), whatever fetch-order prefixed it with, gzipped or not.
const recordingSuffix = "order_recording.json"

// defaultCorpusDir is where replay-add puts recordings for the replay tests
// (coffee/replay_corpus_test.go), relative to the repo root.
const defaultCorpusDir = "coffee/testdata/replays"

func runReplay(args []string) error {
	flagSet := flag.NewFlagSet("replay", flag.ExitOnError)
	savePlans := flagSet.String("save-plans", "", "Directory to save the replay's plan requests in, as save_motion_requests_dir does")
	patchFile := flagSet.String("config-patch", "", "JSON file of coffee config attributes to merge over the recorded ones")
	verbose := flagSet.Bool("v", false, "Print the order's logs")
	showMotions := flagSet.Bool("motions", false, "List every motion the replay planned")
	if err := flagSet.Parse(args); err != nil {
		return err
	}
	if flagSet.NArg() == 0 {
		return fmt.Errorf("usage: beanjamin-cli replay [flags] <recording file or order directory>...")
	}
	paths, err := findRecordings(flagSet.Args())
	if err != nil {
		return err
	}
	patch, err := readConfigPatch(*patchFile)
	if err != nil {
		return err
	}

	logger := logging.NewLogger("replay")
	if !*verbose {
		logger.SetLevel(logging.WARN)
	}
	failed := 0
	for _, path := range paths {
		ok, err := replayOne(path, coffee.ReplayOptions{SavePlansDir: *savePlans, ConfigPatch: patch, Logger: logger}, *showMotions)
		if err != nil {
			fmt.Printf("%s: cannot replay: %v\n", path, err)
		}
		if !ok {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d replay(s) failed", failed, len(paths))
	}
	return nil
}

func replayOne(path string, opts coffee.ReplayOptions, showMotions bool) (bool, error) {
	rec, err := coffee.ReadOrderRecording(path)
	if err != nil {
		return false, err
	}
	res, err := coffee.Replay(context.Background(), rec, opts)
	if err != nil {
		return false, err
	}
	fmt.Print(renderReplay(path, rec, res, showMotions))
	return res.Passed(), nil
}

// renderReplay is the report for one replay: the verdict, then whatever parts
// from the recording.
func renderReplay(path string, rec *coffee.OrderRecording, res *coffee.ReplayResult, showMotions bool) string {
	var b strings.Builder
	verdict := "PASSED"
	if !res.Passed() {
		verdict = "FAILED"
	}
	fmt.Fprintf(&b, "%s: %s %s (order %s) in %s — %d motion(s), %d drift, %d warning(s)\n",
		path, verdict, res.Drink, res.OrderID, res.Took.Round(time.Millisecond), len(res.Motions), len(res.Drift), len(res.Warnings))
	if !res.Passed() {
		fmt.Fprintf(&b, "  failed at %q: %s\n", res.FailedStep, res.Error)
	}
	if rec.Outcome.Error != "" {
		fmt.Fprintf(&b, "  the recorded order failed at %q: %s\n", rec.Outcome.FailedStep, rec.Outcome.Error)
	}
	for _, w := range res.Warnings {
		fmt.Fprintf(&b, "  warning: %s\n", w)
	}
	for _, d := range res.Drift {
		fmt.Fprintf(&b, "  drift: %s\n", d)
	}
	if showMotions {
		for i, m := range res.Motions {
			status := "ok"
			if m.Error != "" {
				status = "FAILED: " + m.Error
			}
			fmt.Fprintf(&b, "  %3d %-40s %-28s %s\n", i+1, m.Label, m.Step, status)
		}
	}
	return b.String()
}

// findRecordings expands each argument to the recordings it names: a file is
// taken as is, a directory is searched for recordings.
func findRecordings(args []string) ([]string, error) {
	var paths []string
	for _, arg := range args {
		info, err := os.Stat(arg)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			paths = append(paths, arg)
			continue
		}
		found := 0
		err = filepath.WalkDir(arg, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && isRecording(d.Name()) {
				paths = append(paths, path)
				found++
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if found == 0 {
			return nil, fmt.Errorf("no order recording (*%s) in %s", recordingSuffix, arg)
		}
	}
	return paths, nil
}

// isRecording reports whether a file found in a directory is a recording: one
// the service saved, or a gzipped one replay-add wrote. Nothing else in an
// order's directory is gzipped JSON.
func isRecording(name string) bool {
	return strings.HasSuffix(name, recordingSuffix) || strings.HasSuffix(name, ".json.gz")
}

func readConfigPatch(path string) (map[string]any, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path) //nolint:gosec // the path is the user's to choose
	if err != nil {
		return nil, err
	}
	patch := map[string]any{}
	if err := json.Unmarshal(data, &patch); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return patch, nil
}

func runReplayAdd(args []string) error {
	flagSet := flag.NewFlagSet("replay-add", flag.ExitOnError)
	name := flagSet.String("name", "", "File name in the corpus, without extension (default <drink>_<order-id prefix>)")
	dir := flagSet.String("dir", defaultCorpusDir, "Corpus directory")
	if err := flagSet.Parse(args); err != nil {
		return err
	}
	if flagSet.NArg() != 1 {
		return fmt.Errorf("usage: beanjamin-cli replay-add [flags] <recording file or order directory>")
	}
	paths, err := findRecordings(flagSet.Args())
	if err != nil {
		return err
	}
	if len(paths) != 1 {
		return fmt.Errorf("%s holds %d recordings; name the file to add", flagSet.Arg(0), len(paths))
	}
	rec, err := coffee.ReadOrderRecording(paths[0])
	if err != nil {
		return err
	}
	if rec.Start.StrandedScene != "" {
		return fmt.Errorf("the order started with a scene a previous run left (%s) and can't be replayed", rec.Start.StrandedScene)
	}
	rec.Scrub()
	base := *name
	if base == "" {
		base = corpusName(rec.Order.Drink, rec.Order.ID)
	}
	if err := os.MkdirAll(*dir, 0o755); err != nil {
		return err
	}
	dst := filepath.Join(*dir, base+".json.gz")
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("%s already exists; pick another --name", dst)
	}
	if err := rec.Write(dst); err != nil {
		return err
	}
	fmt.Printf("added %s (%s, customer details removed)\n", dst, rec.Order.Drink)
	return nil
}

// corpusName is a corpus file name for an order: its drink and the start of its
// ID, safe for a file name.
func corpusName(drink, orderID string) string {
	slug := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return '_'
	}, drink)
	if len(orderID) > 8 {
		orderID = orderID[:8]
	}
	return slug + "_" + orderID
}
