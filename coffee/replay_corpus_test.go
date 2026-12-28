//go:build replay

package coffee

import (
	"context"
	"path/filepath"
	"testing"
)

// TestReplayCorpus replays every recorded order under testdata/replays and
// fails each one that no longer completes. A full order plans for minutes, so
// it runs only under the replay build tag (make replay-test). Recordings are
// added with `beanjamin-cli replay-add`.
func TestReplayCorpus(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("testdata", "replays", "*.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Skip("no recordings in testdata/replays")
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			rec, err := ReadOrderRecording(path)
			if err != nil {
				t.Fatal(err)
			}
			res, err := Replay(context.Background(), rec, ReplayOptions{})
			if err != nil {
				t.Fatalf("cannot replay: %v", err)
			}
			for _, w := range res.Warnings {
				t.Logf("warning: %s", w)
			}
			for _, d := range res.Drift {
				t.Logf("drift: %s", d)
			}
			if !res.Passed() {
				t.Fatalf("%s failed at %q: %s", res.Drink, res.FailedStep, res.Error)
			}
			t.Logf("%s: %d motion(s) in %s", res.Drink, len(res.Motions), res.Took)
		})
	}
}
