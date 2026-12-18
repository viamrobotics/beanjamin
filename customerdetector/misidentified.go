package customerdetector

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"go.viam.com/rdk/components/camera"
)

// misidentifiedDir holds the frames and records of false matches a customer
// reported with "Not me". It sits beside known_faces, never inside it: anything
// under the face-identification picture_directory is embedded and becomes
// recognisable.
const misidentifiedDir = "misidentified"

// misidentification is one reported false match. ActualEmail stays empty until
// the customer says who they really are.
type misidentification struct {
	MatchedEmail string    `json:"matched_email"`
	MatchedName  string    `json:"matched_name"`
	Confidence   float64   `json:"confidence"`
	At           time.Time `json:"at"`
	ActualEmail  string    `json:"actual_email"`
}

func (cd *customerDetector) reportMisidentification(ctx context.Context, matchedEmail string, confidence float64) (map[string]any, error) {
	if err := validateEmail(matchedEmail); err != nil {
		return nil, err
	}
	img, err := camera.DecodeImageFromCamera(ctx, cd.camera, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to capture image: %w", err)
	}
	frame, _ := normalizeBrightness(centerCrop(img))
	id, err := cd.saveMisidentification(frame, matchedEmail, confidence, time.Now())
	if err != nil {
		return nil, err
	}
	cd.logger.Infof("customer reported a false match: %q at confidence %.3f (record %s)", matchedEmail, confidence, id)
	return map[string]any{"id": id}, nil
}

func (cd *customerDetector) saveMisidentification(img image.Image, matchedEmail string, confidence float64, at time.Time) (string, error) {
	if err := validateEmail(matchedEmail); err != nil {
		return "", err
	}
	dir := filepath.Join(cd.dataDir, misidentifiedDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("failed to create misidentified directory: %w", err)
	}

	cd.mu.RLock()
	var name string
	if rec, ok := cd.customers[matchedEmail]; ok {
		name = rec.Name
	}
	cd.mu.RUnlock()

	id := strconv.FormatInt(at.UnixNano(), 10)
	f, err := os.OpenFile(filepath.Join(dir, id+".jpeg"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", fmt.Errorf("failed to create misidentified frame: %w", err)
	}
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 90}); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("failed to encode misidentified frame: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("failed to write misidentified frame: %w", err)
	}

	rec := misidentification{MatchedEmail: matchedEmail, MatchedName: name, Confidence: confidence, At: at}
	if err := cd.writeMisidentification(id, rec); err != nil {
		return "", err
	}
	return id, nil
}

func (cd *customerDetector) resolveMisidentification(id, actualEmail string) (map[string]any, error) {
	if !isRecordID(id) {
		return nil, fmt.Errorf("misidentification id %q is not valid", id)
	}
	if err := validateEmail(actualEmail); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(cd.misidentificationPath(id))
	if err != nil {
		return nil, fmt.Errorf("no misidentification %q: %w", id, err)
	}
	var rec misidentification
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("misidentification %q is unreadable: %w", id, err)
	}
	rec.ActualEmail = actualEmail
	if err := cd.writeMisidentification(id, rec); err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "actual_email": actualEmail}, nil
}

func (cd *customerDetector) misidentificationPath(id string) string {
	return filepath.Join(cd.dataDir, misidentifiedDir, id+".json")
}

func (cd *customerDetector) writeMisidentification(id string, rec misidentification) error {
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to encode misidentification: %w", err)
	}
	if err := os.WriteFile(cd.misidentificationPath(id), raw, 0o600); err != nil {
		return fmt.Errorf("failed to write misidentification: %w", err)
	}
	return nil
}

// isRecordID reports whether id is a record id: a non-empty string of ASCII
// digits, so it can never name a path outside the misidentified directory.
func isRecordID(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
