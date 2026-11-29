// Package customerdetector registers a viam:beanjamin:customer-detector model
// that implements the rdk:service:generic API. It orchestrates the
// viam:vision:face-identification service to register and identify return
// customers by associating captured face embeddings with email addresses.
package customerdetector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"net/mail"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"go.viam.com/rdk/components/camera"
	"go.viam.com/rdk/data"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/module/trace"
	"go.viam.com/rdk/resource"
	generic "go.viam.com/rdk/services/generic"
	"go.viam.com/rdk/services/vision"

	"beanjamin/coffee/order"
)

// Model is the full model triplet for this service.
var Model = resource.NewModel("viam", "beanjamin", "customer-detector")

// knownFacesDir is the subdirectory under DataDir where face images are stored.
const knownFacesDir = "known_faces"

// unknownFaceLabel is what the face-identification vision service labels a
// face it detected but could not match to anyone enrolled.
const unknownFaceLabel = "unknown"

// pendingFacesDir holds captures from a registration that hasn't been
// confirmed yet. It sits outside known_faces (the face-identification
// picture_directory), so a staged face is never embedded: a customer who
// skips or backs out must not become recognisable.
const pendingFacesDir = "pending_faces"

// maxPoses caps the capture slots one registration can stage.
const maxPoses = 16

func init() {
	resource.RegisterService(generic.API, Model,
		resource.Registration[resource.Resource, *Config]{
			Constructor: newCustomerDetector,
		},
	)
}

// Config describes the required and optional attributes for the customer-detector.
type Config struct {
	CameraName          string  `json:"camera_name"`
	VisionServiceName   string  `json:"vision_service_name"`
	DataDir             string  `json:"data_dir"`
	ConfidenceThreshold float64 `json:"confidence_threshold,omitempty"`
	MinFaceAreaFraction float64 `json:"min_face_area_fraction,omitempty"`
}

func (cfg *Config) Validate(path string) ([]string, []string, error) {
	if cfg.CameraName == "" {
		return nil, nil, resource.NewConfigValidationFieldRequiredError(path, "camera_name")
	}
	if cfg.VisionServiceName == "" {
		return nil, nil, resource.NewConfigValidationFieldRequiredError(path, "vision_service_name")
	}
	if cfg.DataDir == "" {
		return nil, nil, resource.NewConfigValidationFieldRequiredError(path, "data_dir")
	}
	reqDeps := []string{camera.Named(cfg.CameraName).String()}
	optDeps := []string{vision.Named(cfg.VisionServiceName).String()}
	return reqDeps, optDeps, nil
}

// orderHistoryEntry is one completed drink.
type orderHistoryEntry struct {
	Drink string `json:"drink"`
	// Beans is absent on entries recorded before beans were their own field,
	// when decaf was a drink id; order.LegacyDrink reads those.
	Beans string `json:"beans,omitempty"`
	// Fulfillment is absent on entries recorded before fulfillment was
	// tracked here; those predate delivery and are read as pickup.
	Fulfillment string    `json:"fulfillment,omitempty"`
	At          time.Time `json:"at"`
}

// customerRecord stores metadata about a registered customer.
type customerRecord struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	ImageDir string `json:"image_dir"`
	// Orders: drink history, oldest first, capped at maxOrderHistory.
	Orders []orderHistoryEntry `json:"orders,omitempty"`
}

// maxOrderHistory caps retained orders per customer.
const maxOrderHistory = 50

type customerDetector struct {
	resource.AlwaysRebuild

	name                resource.Name
	logger              logging.Logger
	camera              camera.Camera
	dataDir             string
	threshold           float64
	minFaceAreaFraction float64
	visionName          string

	mu        sync.RWMutex
	saveMu    sync.Mutex                 // serialises saveCustomers; taken before mu
	customers map[string]*customerRecord // keyed by email
	// pendingNames holds the name given with each staged registration,
	// keyed by email, until finish_registration commits it.
	pendingNames map[string]string
	vision       vision.Service // lazily resolved; may be nil at startup

	// closeCtx outlives any one Status caller so a refresh is not cancelled
	// by the caller that started it; Close cancels it.
	closeCtx    context.Context
	closeCancel context.CancelFunc

	// Status cache, guarded by statusMu. statusRefresh is non-nil while a
	// refresh runs and is closed when it finishes.
	statusMu      sync.Mutex
	statusResult  map[string]any
	statusAt      time.Time
	statusRefresh chan struct{}
	// statusSource and now replace identifyStatus and time.Now in tests.
	statusSource func(context.Context) map[string]any
	now          func() time.Time
}

const (
	// statusMaxAge is how long a Status result is served before the next
	// call refreshes it. Short enough that a customer who just walked up is
	// recognized within a voice turn.
	statusMaxAge = 2 * time.Second
	// statusRefreshTimeout bounds one identification run for Status.
	statusRefreshTimeout = 10 * time.Second
)

func newCustomerDetector(
	ctx context.Context,
	deps resource.Dependencies,
	rawConf resource.Config,
	logger logging.Logger,
) (resource.Resource, error) {
	conf, err := resource.NativeConfig[*Config](rawConf)
	if err != nil {
		return nil, err
	}

	cam, err := camera.FromProvider(deps, conf.CameraName)
	if err != nil {
		return nil, fmt.Errorf("camera %q not found in dependencies: %w", conf.CameraName, err)
	}

	// Ensure data directories exist before the face-identification module
	// starts — it crashes if picture_directory is missing.
	facesDir := filepath.Join(conf.DataDir, knownFacesDir)
	if err := os.MkdirAll(facesDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create known_faces directory: %w", err)
	}
	// Staged captures only live for one kiosk session. Anything left from
	// before a restart was never confirmed, so discard it.
	if err := os.RemoveAll(filepath.Join(conf.DataDir, pendingFacesDir)); err != nil {
		logger.Warnf("failed to discard unconfirmed face captures: %v", err)
	}

	threshold := conf.ConfidenceThreshold
	if threshold == 0 {
		threshold = 0.5
	}

	minFaceAreaFraction := conf.MinFaceAreaFraction
	if minFaceAreaFraction == 0 {
		minFaceAreaFraction = defaultMinFaceAreaFraction
	}

	// Vision service is an optional dependency — it may not be ready yet
	// (e.g. face-identification needed this directory to exist first).
	vis, _ := vision.FromProvider(deps, conf.VisionServiceName)

	cd := &customerDetector{
		name:                rawConf.ResourceName(),
		logger:              logger,
		camera:              cam,
		vision:              vis,
		visionName:          conf.VisionServiceName,
		dataDir:             conf.DataDir,
		threshold:           threshold,
		minFaceAreaFraction: minFaceAreaFraction,
		customers:           make(map[string]*customerRecord),
		pendingNames:        make(map[string]string),
	}
	cd.closeCtx, cd.closeCancel = context.WithCancel(context.Background())

	// Starting empty would let the next enrolment overwrite the file and erase
	// every other customer's name and order history, so an unreadable file
	// keeps the service down until an operator repairs or removes it.
	if err := cd.loadCustomers(); err != nil {
		cd.closeCancel()
		return nil, err
	}

	return cd, nil
}

func (cd *customerDetector) Name() resource.Name {
	return cd.name
}

func (cd *customerDetector) getVision() (vision.Service, error) {
	cd.mu.RLock()
	vis := cd.vision
	cd.mu.RUnlock()
	if vis != nil {
		return vis, nil
	}
	return nil, fmt.Errorf("vision service %q is not available yet", cd.visionName)
}

func (cd *customerDetector) DoCommand(ctx context.Context, cmd map[string]any) (map[string]any, error) {
	ctx, span := trace.StartSpan(ctx, "customer-detector::DoCommand")
	defer span.End()
	if reg, ok := cmd["register_customer"].(map[string]any); ok {
		email, _ := reg["email"].(string)
		name, _ := reg["name"].(string)
		pose := -1
		if p, ok := reg["pose"].(float64); ok {
			if p < 0 || p >= maxPoses || p != float64(int(p)) {
				return nil, fmt.Errorf("pose must be an integer in [0, %d), got %v", maxPoses, p)
			}
			pose = int(p)
		}
		return cd.registerCustomer(ctx, name, email, pose)
	}
	if email, ok := cmd["finish_registration"].(string); ok {
		return cd.finishRegistration(ctx, email)
	}
	if email, ok := cmd["cancel_registration"].(string); ok {
		return cd.cancelRegistration(email)
	}
	if _, ok := cmd["identify_customer"]; ok {
		return cd.identifyCustomer(ctx)
	}
	if _, ok := cmd["list_customers"]; ok {
		return cd.listCustomers()
	}
	if email, ok := cmd["remove_customer"].(string); ok {
		return cd.removeCustomer(ctx, email)
	}
	if email, ok := cmd["list_faces"].(string); ok {
		return cd.listFaces(email)
	}
	if del, ok := cmd["delete_face"].(map[string]any); ok {
		email, _ := del["email"].(string)
		file, _ := del["file"].(string)
		return cd.deleteFace(ctx, email, file)
	}
	if _, ok := cmd["normalize_faces"]; ok {
		return cd.normalizeFaces(ctx)
	}
	if rec, ok := cmd["record_order"].(map[string]any); ok {
		email, _ := rec["email"].(string)
		drink, _ := rec["drink"].(string)
		beans, _ := rec["beans"].(string)
		fulfillment, _ := rec["fulfillment"].(string)
		return cd.recordOrder(email, drink, beans, fulfillment)
	}
	if email, ok := cmd["get_usual"].(string); ok {
		return cd.getUsual(email)
	}
	if _, ok := cmd["get_info"]; ok {
		return map[string]any{
			"camera_name": cd.camera.Name().ShortName(),
		}, nil
	}
	return nil, fmt.Errorf("unknown command, supported: register_customer, finish_registration, cancel_registration, identify_customer, list_customers, remove_customer, list_faces, delete_face, normalize_faces, record_order, get_usual, get_info")
}

// registerCustomer captures an image from the camera and stages it for the
// given email address. Nothing is enrolled until finishRegistration commits
// the staged faces; cancelRegistration discards them. A non-negative pose
// names the capture slot, so retaking a pose replaces its photo instead of
// adding another.
func (cd *customerDetector) registerCustomer(ctx context.Context, name, email string, pose int) (map[string]any, error) {
	if err := validateEmail(email); err != nil {
		return nil, err
	}
	if name == "" {
		return nil, fmt.Errorf("name must not be empty")
	}

	img, err := camera.DecodeImageFromCamera(ctx, cd.camera, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to capture image: %w", err)
	}

	// Saved at a standard brightness, to match the corrected frames identify
	// compares them with (see normalizeBrightness).
	face, _ := normalizeBrightness(centerCrop(img))
	imgPath, err := cd.stageFace(email, pose, face)
	if err != nil {
		return nil, err
	}

	cd.mu.Lock()
	cd.pendingNames[email] = name
	cd.mu.Unlock()

	cd.logger.Infof("staged face image for %q at %s", email, imgPath)

	return map[string]any{
		"registered": email,
		"name":       name,
		"image_path": imgPath,
	}, nil
}

// stageFace writes img into the email's pending directory, in the slot for
// pose, or in the next free slot when pose is negative.
func (cd *customerDetector) stageFace(email string, pose int, img image.Image) (string, error) {
	pendingDir, err := cd.pendingDir(email)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(pendingDir, 0o700); err != nil {
		return "", fmt.Errorf("failed to create pending face directory: %w", err)
	}

	slot := pose + 1
	if pose < 0 {
		entries, _ := os.ReadDir(pendingDir)
		slot = len(entries) + 1
	}
	imgPath := filepath.Join(pendingDir, fmt.Sprintf("face_%d.jpeg", slot))

	f, err := os.OpenFile(imgPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", fmt.Errorf("failed to create face image file: %w", err)
	}
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 90}); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("failed to encode face image: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("failed to write face image: %w", err)
	}
	return imgPath, nil
}

// finishRegistration commits the customer's staged faces into known_faces,
// saves their record, and has the vision service recompute its embeddings
// so the new faces become recognisable.
func (cd *customerDetector) finishRegistration(ctx context.Context, email string) (map[string]any, error) {
	customerDir, err := cd.customerDir(email)
	if err != nil {
		return nil, err
	}
	pendingDir, err := cd.pendingDir(email)
	if err != nil {
		return nil, err
	}

	staged, err := os.ReadDir(pendingDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("failed to read staged faces: %w", err)
	}

	cd.mu.RLock()
	rec, exists := cd.customers[email]
	name, hasPending := cd.pendingNames[email]
	cd.mu.RUnlock()
	if len(staged) == 0 && !exists {
		return nil, fmt.Errorf("no staged faces for %q — call register_customer first", email)
	}
	if !hasPending && exists {
		name = rec.Name
	}

	// Resolve the vision service before moving anything, so a missing
	// dependency leaves the capture staged rather than half-committed.
	vis, err := cd.getVision()
	if err != nil {
		return nil, err
	}

	if len(staged) > 0 {
		if err := os.MkdirAll(customerDir, 0o755); err != nil {
			return nil, fmt.Errorf("failed to create customer directory: %w", err)
		}
		// Committed faces get a unique name so they never overwrite the
		// samples from an earlier registration of the same customer.
		stamp := time.Now().UnixNano()
		for i, e := range staged {
			src := filepath.Join(pendingDir, e.Name())
			dst := filepath.Join(customerDir, fmt.Sprintf("face_%d_%d.jpeg", stamp, i+1))
			if err := os.Rename(src, dst); err != nil {
				return nil, fmt.Errorf("failed to commit face image: %w", err)
			}
		}
		if err := os.RemoveAll(pendingDir); err != nil {
			cd.logger.Warnf("failed to clear staged faces for %q: %v", email, err)
		}

		cd.mu.Lock()
		next := &customerRecord{Name: name, Email: email, ImageDir: customerDir}
		if prev, ok := cd.customers[email]; ok {
			next.Orders = prev.Orders
		}
		cd.customers[email] = next
		delete(cd.pendingNames, email)
		cd.mu.Unlock()

		if err := cd.saveCustomers(); err != nil {
			return nil, fmt.Errorf("failed to persist customer records: %w", err)
		}
	}

	if _, err := vis.DoCommand(ctx, map[string]any{
		"command": "recompute_embeddings",
	}); err != nil {
		return nil, fmt.Errorf("failed to recompute embeddings: %w", err)
	}

	entries, _ := os.ReadDir(customerDir)
	cd.logger.Infof("finished registration for %q with %d face images", email, len(entries))

	return map[string]any{
		"email":       email,
		"name":        name,
		"face_images": len(entries),
	}, nil
}

// cancelRegistration discards the customer's staged faces. It is idempotent
// and never touches faces already committed by an earlier registration.
func (cd *customerDetector) cancelRegistration(email string) (map[string]any, error) {
	pendingDir, err := cd.pendingDir(email)
	if err != nil {
		return nil, err
	}
	staged, _ := os.ReadDir(pendingDir)
	if err := os.RemoveAll(pendingDir); err != nil {
		return nil, fmt.Errorf("failed to discard staged faces: %w", err)
	}

	cd.mu.Lock()
	delete(cd.pendingNames, email)
	cd.mu.Unlock()

	return map[string]any{
		"cancelled": email,
		"discarded": len(staged),
	}, nil
}

// defaultMinFaceAreaFraction is the minimum fraction of the (center-cropped)
// image area a face bounding box must cover to be considered a valid identify
// candidate. 0.08 corresponds to a face spanning ~28% of the frame linearly.
const defaultMinFaceAreaFraction = 0.08

// identifyCustomer captures an image and runs face detection against known
// customers, returning the best match above the confidence threshold whose
// bounding box covers at least min_face_area_fraction of the image. When
// multiple detections qualify, the largest (by bounding-box area) wins.
func (cd *customerDetector) identifyCustomer(ctx context.Context) (map[string]any, error) {
	vis, err := cd.getVision()
	if err != nil {
		return nil, err
	}

	img, err := camera.DecodeImageFromCamera(ctx, cd.camera, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to capture image: %w", err)
	}

	img, _ = normalizeBrightness(centerCrop(img))

	bounds := img.Bounds()
	imageArea := bounds.Dx() * bounds.Dy()
	if imageArea == 0 {
		return nil, fmt.Errorf("captured image has zero area")
	}

	namedImg, err := camera.NamedImageFromImage(img, "", "", data.Annotations{})
	if err != nil {
		return nil, fmt.Errorf("failed to wrap image: %w", err)
	}
	detections, err := vis.Detections(ctx, &namedImg, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get detections: %w", err)
	}

	var bestLabel string
	var bestConf float64
	var bestArea int
	for _, d := range detections {
		if d.Score() < cd.threshold || d.Label() == unknownFaceLabel {
			continue
		}
		bb := d.BoundingBox()
		if bb == nil {
			continue
		}
		area := bb.Dx() * bb.Dy()
		if float64(area)/float64(imageArea) < cd.minFaceAreaFraction {
			continue
		}
		if area > bestArea {
			bestArea = area
			bestConf = d.Score()
			bestLabel = d.Label()
		}
	}

	if bestLabel == "" {
		return map[string]any{
			"identified":     false,
			"message":        "no known customer detected",
			"num_detections": len(detections),
		}, nil
	}

	cd.mu.RLock()
	rec, isRegistered := cd.customers[bestLabel]
	cd.mu.RUnlock()

	result := map[string]any{
		"identified":    true,
		"email":         bestLabel,
		"confidence":    bestConf,
		"is_registered": isRegistered,
	}
	if isRegistered {
		result["name"] = rec.Name
	}
	return result, nil
}

func (cd *customerDetector) listCustomers() (map[string]any, error) {
	cd.mu.RLock()
	defer cd.mu.RUnlock()

	customers := make([]map[string]any, 0, len(cd.customers))
	for _, rec := range cd.customers {
		customers = append(customers, map[string]any{
			"name":  rec.Name,
			"email": rec.Email,
		})
	}

	return map[string]any{
		"customers": customers,
		"count":     len(customers),
	}, nil
}

func (cd *customerDetector) removeCustomer(ctx context.Context, email string) (map[string]any, error) {
	cd.mu.Lock()
	rec, exists := cd.customers[email]
	if !exists {
		cd.mu.Unlock()
		return nil, fmt.Errorf("customer %q not found", email)
	}
	// ImageDir comes from customers.json, which may hold a record written
	// before emails were validated; RemoveAll on it must never reach
	// outside known_faces.
	if !cd.isCustomerDir(rec.ImageDir) {
		cd.mu.Unlock()
		return nil, fmt.Errorf("refusing to remove %q: image directory %q is not directly under %s",
			email, rec.ImageDir, filepath.Join(cd.dataDir, knownFacesDir))
	}
	delete(cd.customers, email)
	cd.mu.Unlock()

	// Remove the face images directory.
	if err := os.RemoveAll(rec.ImageDir); err != nil {
		cd.logger.Warnf("failed to remove images for %q: %v", email, err)
	}

	if err := cd.saveCustomers(); err != nil {
		cd.logger.Warnf("failed to persist customer records: %v", err)
	}

	// Recompute embeddings so the vision service forgets this face.
	if vis, err := cd.getVision(); err == nil {
		if _, err := vis.DoCommand(ctx, map[string]any{
			"command": "recompute_embeddings",
		}); err != nil {
			cd.logger.Warnf("failed to recompute embeddings after removing %q: %v", email, err)
		}
	}

	return map[string]any{
		"removed": email,
	}, nil
}

// recordOrder appends a drink, its beans, and its fulfillment to a customer's
// history; unknown email is a no-op. Empty beans means the regular beans;
// empty fulfillment means pickup.
func (cd *customerDetector) recordOrder(email, drink, beans, fulfillment string) (map[string]any, error) {
	if email == "" || drink == "" {
		return nil, fmt.Errorf("record_order requires both email and drink")
	}
	if fulfillment == "" {
		fulfillment = order.FulfillmentPickup
	}

	cd.mu.Lock()
	rec, exists := cd.customers[email]
	if !exists {
		cd.mu.Unlock()
		cd.logger.Debugf("record_order: no customer for %q — nothing to remember", email)
		return map[string]any{"recorded": false, "reason": "unknown customer"}, nil
	}
	// Callers that predate beans send decaf as a drink id.
	drink, beans = order.LegacyDrink(drink, beans, false)
	rec.Orders = append(rec.Orders, orderHistoryEntry{Drink: drink, Beans: beans, Fulfillment: fulfillment, At: time.Now()})
	if len(rec.Orders) > maxOrderHistory {
		rec.Orders = append([]orderHistoryEntry(nil), rec.Orders[len(rec.Orders)-maxOrderHistory:]...)
	}
	count := len(rec.Orders)
	cd.mu.Unlock()

	if err := cd.saveCustomers(); err != nil {
		return nil, fmt.Errorf("failed to persist order history: %w", err)
	}
	cd.logger.Infof("recorded %q (%s) for %q (%d in history)", order.DrinkLabel(drink, beans), fulfillment, email, count)
	return map[string]any{"recorded": true, "email": email, "drink": drink, "beans": beans, "fulfillment": fulfillment}, nil
}

// getUsual returns the customer's frequent orders (see frequentOrders), or
// {has_usual:false} if they have no recorded history at all.
func (cd *customerDetector) getUsual(email string) (map[string]any, error) {
	if email == "" {
		return nil, fmt.Errorf("get_usual requires an email")
	}

	cd.mu.RLock()
	defer cd.mu.RUnlock()

	rec, exists := cd.customers[email]
	if !exists || len(rec.Orders) == 0 {
		return map[string]any{"has_usual": false}, nil
	}
	usuals := frequentOrders(rec.Orders)
	if len(usuals) == 0 {
		return map[string]any{"has_usual": false}, nil
	}
	wire := make([]map[string]any, len(usuals))
	for i, u := range usuals {
		wire[i] = map[string]any{
			// drink keeps the legacy decaf ids (order.WireDrink): the kiosk
			// orders a usual by this id alone, and must not drop the decaf.
			"drink":       order.WireDrink(u.drink, u.beans),
			"beans":       u.beans,
			"fulfillment": u.fulfillment,
			"count":       u.count,
		}
	}
	return map[string]any{"has_usual": true, "usuals": wire}, nil
}

// drinkChoice is a drink, its beans, and its fulfillment together: the unit a
// usual is counted in, so a decaf lungo and a lungo, or a pickup and a
// delivery of the same drink, are different usuals.
type drinkChoice struct{ drink, beans, fulfillment string }

// minFrequentFraction is the minimum share of a customer's order history a
// choice must have to be offered back as a quick reorder.
const minFrequentFraction = 0.25

// frequentOrder is a drink choice frequent enough to offer as a quick
// reorder, together with how many times the customer ordered it.
type frequentOrder struct {
	drinkChoice
	count int
}

// frequentOrders lists every drink/beans/fulfillment choice making up at
// least minFrequentFraction of the customer's order history, most-frequent
// first, ties broken toward the most recent. If the history is varied enough
// that nothing clears the threshold, the single most-frequent choice is
// returned alone, so a customer with real order history is never left with
// none; nil is returned only when there is no history at all. Entries from
// before beans or fulfillment were recorded are read through
// order.LegacyDrink and default to pickup, so an old "decaf" counts as a
// decaf espresso and predates delivery entirely.
func frequentOrders(orders []orderHistoryEntry) []frequentOrder {
	total := len(orders)
	if total == 0 {
		return nil
	}

	// Tally each choice's count and its most-recent timestamp.
	counts := make(map[drinkChoice]int)
	lastAt := make(map[drinkChoice]time.Time)
	for _, o := range orders {
		drink, beans := order.LegacyDrink(o.Drink, o.Beans, false)
		fulfillment := o.Fulfillment
		if fulfillment == "" {
			fulfillment = order.FulfillmentPickup
		}
		c := drinkChoice{drink, beans, fulfillment}
		counts[c]++
		if o.At.After(lastAt[c]) {
			lastAt[c] = o.At
		}
	}

	all := make([]frequentOrder, 0, len(counts))
	for c, n := range counts {
		all = append(all, frequentOrder{c, n})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].count != all[j].count {
			return all[i].count > all[j].count
		}
		return lastAt[all[i].drinkChoice].After(lastAt[all[j].drinkChoice])
	})

	var out []frequentOrder
	for _, fo := range all {
		// minFrequentFraction is a power-of-two fraction and total is well
		// within float64's exact integer range, so this comparison is exact.
		if float64(fo.count) >= minFrequentFraction*float64(total) {
			out = append(out, fo)
		}
	}
	if len(out) == 0 {
		out = all[:1]
	}
	return out
}

// maxEmailLen is the RFC 5321 limit on a forward path.
const maxEmailLen = 254

// validateEmail rejects anything that is not a bare email address. The email
// names the customer's face directory (the face-identification label), so it
// must be exactly one path component: a separator or a "." / ".." name would
// let a kiosk entry write, and a later remove_customer delete, outside
// known_faces.
func validateEmail(email string) error {
	if email == "" {
		return fmt.Errorf("email must not be empty")
	}
	if len(email) > maxEmailLen {
		return fmt.Errorf("email must be at most %d characters", maxEmailLen)
	}
	if strings.ContainsAny(email, `/\`) || email == "." || email == ".." {
		return fmt.Errorf("email %q is not a valid address", email)
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return fmt.Errorf("email %q is not a valid address", email)
	}
	return nil
}

// customerDir validates email and returns the face-image directory it names.
func (cd *customerDetector) customerDir(email string) (string, error) {
	if err := validateEmail(email); err != nil {
		return "", err
	}
	return filepath.Join(cd.dataDir, knownFacesDir, email), nil
}

// pendingDir validates email and returns the directory staging its captures.
func (cd *customerDetector) pendingDir(email string) (string, error) {
	if err := validateEmail(email); err != nil {
		return "", err
	}
	return filepath.Join(cd.dataDir, pendingFacesDir, email), nil
}

// isCustomerDir reports whether dir is a direct child of known_faces.
func (cd *customerDetector) isCustomerDir(dir string) bool {
	root := filepath.Clean(filepath.Join(cd.dataDir, knownFacesDir))
	dir = filepath.Clean(dir)
	base := filepath.Base(dir)
	return filepath.Dir(dir) == root && base != "." && base != ".."
}

// customersFilePath returns the path to the JSON file that persists customer records.
func (cd *customerDetector) customersFilePath() string {
	return filepath.Join(cd.dataDir, "customers.json")
}

// loadCustomers reads customers.json. A missing file is an empty store; a file
// that exists but cannot be read or parsed is an error.
func (cd *customerDetector) loadCustomers() error {
	path := cd.customersFilePath()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading customer records %s: %w", path, err)
	}

	customers := make(map[string]*customerRecord)
	if err := json.Unmarshal(data, &customers); err != nil {
		return fmt.Errorf("parsing customer records %s (repair or move it aside to start empty): %w", path, err)
	}
	cd.mu.Lock()
	defer cd.mu.Unlock()
	cd.customers = customers
	return nil
}

// saveCustomers writes customers.json through a synced temp file and a rename,
// so a crash or power loss mid-write leaves the previous file intact rather
// than a truncated one. saveMu orders whole saves: without it, two saves could
// encode in one order and land on disk in the other, leaving the older
// snapshot in place.
func (cd *customerDetector) saveCustomers() error {
	cd.saveMu.Lock()
	defer cd.saveMu.Unlock()

	cd.mu.RLock()
	data, err := json.MarshalIndent(cd.customers, "", "  ")
	cd.mu.RUnlock()
	if err != nil {
		return fmt.Errorf("encoding customer records: %w", err)
	}

	path := cd.customersFilePath()
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("writing customer records: %w", err)
	}
	// A no-op once the rename below has moved the file into place.
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing customer records: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("writing customer records: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("writing customer records: %w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("writing customer records: %w", err)
	}
	return nil
}

// Status reports who is at the camera and their frequent orders; a miss is
// {recognized:false}.
//
// Callers poll it (voice-command reads it every 500 ms with a 1 s timeout),
// while one identification is a camera grab plus a face-model pass that can
// take longer than that. So Status never runs an identification on the
// caller's context: it returns a result no older than statusMaxAge, and
// otherwise waits for the single refresh in flight, which runs on its own
// bounded context. A caller that gives up early leaves the refresh running
// for the next caller instead of cancelling it and starting another, so
// polling never queues more than one request on the vision service.
func (cd *customerDetector) Status(ctx context.Context) (map[string]any, error) {
	cd.statusMu.Lock()
	if cd.statusResult != nil && cd.clock().Sub(cd.statusAt) < statusMaxAge {
		res := cd.statusResult
		cd.statusMu.Unlock()
		return res, nil
	}
	done := cd.statusRefresh
	if done == nil {
		done = make(chan struct{})
		cd.statusRefresh = done
		go cd.refreshStatus(done)
	}
	cd.statusMu.Unlock()

	select {
	case <-done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	cd.statusMu.Lock()
	defer cd.statusMu.Unlock()
	return cd.statusResult, nil
}

// refreshStatus runs one identification for Status, caches its result, and
// closes done. A failed identification is cached as {recognized:false} too,
// so a broken camera or vision service is retried once per statusMaxAge rather
// than on every call.
func (cd *customerDetector) refreshStatus(done chan struct{}) {
	parent := cd.closeCtx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, statusRefreshTimeout)
	defer cancel()

	identify := cd.identifyStatus
	if cd.statusSource != nil {
		identify = cd.statusSource
	}
	res := identify(ctx)

	cd.statusMu.Lock()
	cd.statusResult, cd.statusAt, cd.statusRefresh = res, cd.clock(), nil
	cd.statusMu.Unlock()
	close(done)
}

func (cd *customerDetector) clock() time.Time {
	if cd.now != nil {
		return cd.now()
	}
	return time.Now()
}

// identifyStatus identifies whoever is at the camera and shapes the result for
// Status.
func (cd *customerDetector) identifyStatus(ctx context.Context) map[string]any {
	ctx, span := trace.StartSpan(ctx, "customer-detector::Status")
	defer span.End()

	res, err := cd.identifyCustomer(ctx)
	if err != nil {
		cd.logger.Debugf("Status identify failed: %v", err)
		return map[string]any{"recognized": false}
	}
	if identified, _ := res["identified"].(bool); !identified {
		return map[string]any{"recognized": false}
	}

	status := map[string]any{
		"recognized": true,
		"confidence": res["confidence"],
	}
	email, _ := res["email"].(string)
	if email != "" {
		status["email"] = email
	}
	if name, ok := res["name"].(string); ok && name != "" {
		status["name"] = name
	}
	if email != "" {
		if res, err := cd.getUsual(email); err == nil {
			if has, _ := res["has_usual"].(bool); has {
				if usuals, ok := res["usuals"].([]map[string]any); ok && len(usuals) > 0 {
					// []any of map[string]any, not a typed slice: RDK's
					// Status() serializer (structpb) rejects anything else.
					wire := make([]any, len(usuals))
					for i, u := range usuals {
						wire[i] = u
					}
					status["usuals"] = wire
				}
			}
		}
	}
	return status
}

func (cd *customerDetector) Close(context.Context) error {
	if cd.closeCancel != nil {
		cd.closeCancel()
	}
	return nil
}

func centerCrop(img image.Image) image.Image {
	b := img.Bounds()
	size := b.Dx()
	if b.Dy() < size {
		size = b.Dy()
	}
	x0 := b.Min.X + (b.Dx()-size)/2
	y0 := b.Min.Y + (b.Dy()-size)/2
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.Draw(dst, dst.Bounds(), img, image.Pt(x0, y0), draw.Src)
	return dst
}
