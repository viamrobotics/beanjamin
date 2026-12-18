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

var Model = resource.NewModel("viam", "beanjamin", "customer-detector")

const knownFacesDir = "known_faces"

// unknownFaceLabel is what the face-identification vision service labels a
// face it detected but could not match to anyone enrolled.
const unknownFaceLabel = "unknown"

// pendingFacesDir holds captures from a registration that hasn't been
// confirmed yet. It sits outside known_faces (the face-identification
// picture_directory), so a staged face is never embedded: a customer who
// skips or backs out must not become recognisable.
const pendingFacesDir = "pending_faces"

const maxPoses = 16

func init() {
	resource.RegisterService(generic.API, Model,
		resource.Registration[resource.Resource, *Config]{
			Constructor: newCustomerDetector,
		},
	)
}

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

type orderHistoryEntry struct {
	Drink       string    `json:"drink"`
	Beans       string    `json:"beans,omitempty"`
	Fulfillment string    `json:"fulfillment,omitempty"`
	At          time.Time `json:"at"`
}

type customerRecord struct {
	Name     string              `json:"name"`
	Email    string              `json:"email"`
	ImageDir string              `json:"image_dir"`
	Orders   []orderHistoryEntry `json:"orders,omitempty"`
}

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

	mu           sync.RWMutex
	saveMu       sync.Mutex
	customers    map[string]*customerRecord
	pendingNames map[string]string
	vision       vision.Service

	closeCtx    context.Context
	closeCancel context.CancelFunc

	statusMu      sync.Mutex
	statusResult  map[string]any
	statusAt      time.Time
	statusRefresh chan struct{}
	statusSource  func(context.Context) map[string]any
	now           func() time.Time
}

const (
	statusMaxAge         = 2 * time.Second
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

	facesDir := filepath.Join(conf.DataDir, knownFacesDir)
	if err := os.MkdirAll(facesDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create known_faces directory: %w", err)
	}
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
	if rep, ok := cmd["report_misidentification"].(map[string]any); ok {
		email, _ := rep["matched_email"].(string)
		confidence, _ := rep["confidence"].(float64)
		return cd.reportMisidentification(ctx, email, confidence)
	}
	if res, ok := cmd["resolve_misidentification"].(map[string]any); ok {
		id, _ := res["id"].(string)
		email, _ := res["actual_email"].(string)
		return cd.resolveMisidentification(id, email)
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
	return nil, fmt.Errorf("unknown command, supported: register_customer, finish_registration, cancel_registration, identify_customer, list_customers, remove_customer, list_faces, delete_face, report_misidentification, resolve_misidentification, normalize_faces, record_order, get_usual, get_info")
}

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

	vis, err := cd.getVision()
	if err != nil {
		return nil, err
	}

	if len(staged) > 0 {
		if err := os.MkdirAll(customerDir, 0o755); err != nil {
			return nil, fmt.Errorf("failed to create customer directory: %w", err)
		}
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

const defaultMinFaceAreaFraction = 0.08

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
	if !cd.isCustomerDir(rec.ImageDir) {
		cd.mu.Unlock()
		return nil, fmt.Errorf("refusing to remove %q: image directory %q is not directly under %s",
			email, rec.ImageDir, filepath.Join(cd.dataDir, knownFacesDir))
	}
	delete(cd.customers, email)
	cd.mu.Unlock()

	if err := os.RemoveAll(rec.ImageDir); err != nil {
		cd.logger.Warnf("failed to remove images for %q: %v", email, err)
	}

	if err := cd.saveCustomers(); err != nil {
		cd.logger.Warnf("failed to persist customer records: %v", err)
	}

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
			"drink":       order.WireDrink(u.drink, u.beans),
			"beans":       u.beans,
			"fulfillment": u.fulfillment,
			"count":       u.count,
		}
	}
	return map[string]any{"has_usual": true, "usuals": wire}, nil
}

type drinkChoice struct{ drink, beans, fulfillment string }

// choice must have to be offered back as a quick reorder.
const minFrequentFraction = 0.25

// reorder, together with how many times the customer ordered it.
type frequentOrder struct {
	drinkChoice
	count int
}

func frequentOrders(orders []orderHistoryEntry) []frequentOrder {
	total := len(orders)
	if total == 0 {
		return nil
	}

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

func (cd *customerDetector) customerDir(email string) (string, error) {
	if err := validateEmail(email); err != nil {
		return "", err
	}
	return filepath.Join(cd.dataDir, knownFacesDir, email), nil
}

func (cd *customerDetector) pendingDir(email string) (string, error) {
	if err := validateEmail(email); err != nil {
		return "", err
	}
	return filepath.Join(cd.dataDir, pendingFacesDir, email), nil
}

func (cd *customerDetector) isCustomerDir(dir string) bool {
	root := filepath.Clean(filepath.Join(cd.dataDir, knownFacesDir))
	dir = filepath.Clean(dir)
	base := filepath.Base(dir)
	return filepath.Dir(dir) == root && base != "." && base != ".."
}

func (cd *customerDetector) customersFilePath() string {
	return filepath.Join(cd.dataDir, "customers.json")
}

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
