package customerdetector

import (
	"context"
	"errors"
	"image"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.viam.com/rdk/components/camera"
	"go.viam.com/rdk/logging"
	"go.viam.com/rdk/resource"
	"go.viam.com/rdk/services/generic"
	"go.viam.com/rdk/testutils/inject"
)

func newTestDetector(t *testing.T) *customerDetector {
	t.Helper()
	dataDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dataDir, knownFacesDir), 0o755); err != nil {
		t.Fatal(err)
	}
	return &customerDetector{
		logger:       logging.NewTestLogger(t),
		dataDir:      dataDir,
		customers:    make(map[string]*customerRecord),
		pendingNames: make(map[string]string),
	}
}

func TestValidateEmail(t *testing.T) {
	valid := []string{
		"alice@example.com",
		"first.last+coffee@example.co.uk",
	}
	for _, email := range valid {
		if err := validateEmail(email); err != nil {
			t.Errorf("validateEmail(%q) = %v, want nil", email, err)
		}
	}

	invalid := []string{
		"",
		".",
		"..",
		"../../etc",
		"a@b.com/../../x",
		`a@b.com\..\x`,
		"alice",
		"Alice <alice@example.com>",
		" alice@example.com",
		string(make([]byte, maxEmailLen+1)),
	}
	for _, email := range invalid {
		if err := validateEmail(email); err == nil {
			t.Errorf("validateEmail(%q) = nil, want an error", email)
		}
	}
}

func TestRegisterCustomerRejectsTraversalBeforeCapture(t *testing.T) {
	cd := newTestDetector(t)

	for _, email := range []string{"..", ".", "../outside", "a@b.com/../../x"} {
		if _, err := cd.registerCustomer(context.Background(), "Mallory", email, -1); err == nil {
			t.Fatalf("registerCustomer(%q) succeeded, want an error", email)
		}
	}

	if _, err := os.Stat(filepath.Join(cd.dataDir, "outside")); !os.IsNotExist(err) {
		t.Fatalf("traversal email created a directory outside known_faces: %v", err)
	}
	if len(cd.customers) != 0 {
		t.Fatalf("rejected registrations stored %d records", len(cd.customers))
	}
}

func TestRemoveCustomerRefusesImageDirOutsideKnownFaces(t *testing.T) {
	cd := newTestDetector(t)
	sentinel := filepath.Join(cd.dataDir, "customers.json")
	if err := os.WriteFile(sentinel, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	cd.customers[".."] = &customerRecord{Name: "Mallory", Email: "..", ImageDir: cd.dataDir}

	if _, err := cd.removeCustomer(context.Background(), ".."); err == nil {
		t.Fatal("removeCustomer succeeded on an ImageDir outside known_faces, want an error")
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("data_dir contents were deleted: %v", err)
	}
	if _, ok := cd.customers[".."]; !ok {
		t.Fatal("refused removal still dropped the record")
	}
}

func TestRemoveCustomerDeletesOwnImageDir(t *testing.T) {
	cd := newTestDetector(t)
	dir, err := cd.customerDir("alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "face_1.jpeg"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cd.customers["alice@example.com"] = &customerRecord{Name: "Alice", Email: "alice@example.com", ImageDir: dir}

	if _, err := cd.removeCustomer(context.Background(), "alice@example.com"); err != nil {
		t.Fatalf("removeCustomer: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("customer image directory still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cd.dataDir, knownFacesDir)); err != nil {
		t.Fatalf("known_faces itself was removed: %v", err)
	}
}

func stageTestFace(t *testing.T, cd *customerDetector, name, email string, pose int) string {
	t.Helper()
	path, err := cd.stageFace(email, pose, image.NewRGBA(image.Rect(0, 0, 8, 8)))
	if err != nil {
		t.Fatalf("stageFace: %v", err)
	}
	cd.pendingNames[email] = name
	return path
}

func withVision(cd *customerDetector) *int {
	recomputes := 0
	vis := inject.NewVisionService("face-id")
	vis.DoCommandFunc = func(context.Context, map[string]any) (map[string]any, error) {
		recomputes++
		return map[string]any{}, nil
	}
	cd.vision = vis
	return &recomputes
}

func countFiles(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func TestStagedFacesStayOutOfKnownFaces(t *testing.T) {
	cd := newTestDetector(t)
	path := stageTestFace(t, cd, "Alice", "alice@example.com", 0)

	rel, err := filepath.Rel(filepath.Join(cd.dataDir, knownFacesDir), path)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.IsLocal(rel) {
		t.Fatalf("staged face %s is inside known_faces, where it would be embedded", path)
	}
	if len(cd.customers) != 0 {
		t.Fatal("staging a face saved a customer record")
	}
}

func TestRetakeReplacesItsPose(t *testing.T) {
	cd := newTestDetector(t)
	for _, pose := range []int{0, 1, 2, 1} {
		stageTestFace(t, cd, "Alice", "alice@example.com", pose)
	}
	pending, _ := cd.pendingDir("alice@example.com")
	if got := countFiles(t, pending); got != 3 {
		t.Fatalf("staged %d faces after retaking pose 1, want 3", got)
	}
}

func TestCancelRegistrationDiscardsStagedFaces(t *testing.T) {
	cd := newTestDetector(t)
	recomputes := withVision(cd)
	for pose := range 3 {
		stageTestFace(t, cd, "Alice", "alice@example.com", pose)
	}

	res, err := cd.cancelRegistration("alice@example.com")
	if err != nil {
		t.Fatalf("cancelRegistration: %v", err)
	}
	if res["discarded"] != 3 {
		t.Fatalf("discarded = %v, want 3", res["discarded"])
	}
	pending, _ := cd.pendingDir("alice@example.com")
	if got := countFiles(t, pending); got != 0 {
		t.Fatalf("%d staged faces survived cancel", got)
	}
	if _, err := cd.finishRegistration(context.Background(), "alice@example.com"); err == nil {
		t.Fatal("finishRegistration after cancel succeeded, want an error")
	}
	if *recomputes != 0 {
		t.Fatalf("recompute_embeddings ran %d times for a cancelled registration", *recomputes)
	}

	if _, err := cd.cancelRegistration("alice@example.com"); err != nil {
		t.Fatalf("second cancelRegistration: %v", err)
	}
}

func TestCancelRegistrationKeepsCommittedFaces(t *testing.T) {
	cd := newTestDetector(t)
	withVision(cd)
	stageTestFace(t, cd, "Alice", "alice@example.com", 0)
	if _, err := cd.finishRegistration(context.Background(), "alice@example.com"); err != nil {
		t.Fatal(err)
	}

	stageTestFace(t, cd, "Alice", "alice@example.com", 0)
	if _, err := cd.cancelRegistration("alice@example.com"); err != nil {
		t.Fatal(err)
	}

	dir, _ := cd.customerDir("alice@example.com")
	if got := countFiles(t, dir); got != 1 {
		t.Fatalf("committed faces = %d after cancelling a re-registration, want 1", got)
	}
	if _, ok := cd.customers["alice@example.com"]; !ok {
		t.Fatal("cancelling a re-registration dropped the existing record")
	}
}

func TestFinishRegistrationCommitsFacesAndKeepsHistory(t *testing.T) {
	cd := newTestDetector(t)
	recomputes := withVision(cd)
	dir, _ := cd.customerDir("alice@example.com")
	cd.customers["alice@example.com"] = &customerRecord{
		Name: "Alice", Email: "alice@example.com", ImageDir: dir,
		Orders: []orderHistoryEntry{{Drink: "espresso"}},
	}
	for pose := range 3 {
		stageTestFace(t, cd, "Alice S", "alice@example.com", pose)
	}

	res, err := cd.finishRegistration(context.Background(), "alice@example.com")
	if err != nil {
		t.Fatalf("finishRegistration: %v", err)
	}
	if res["face_images"] != 3 {
		t.Fatalf("face_images = %v, want 3", res["face_images"])
	}
	if *recomputes != 1 {
		t.Fatalf("recompute_embeddings ran %d times, want 1", *recomputes)
	}
	pending, _ := cd.pendingDir("alice@example.com")
	if got := countFiles(t, pending); got != 0 {
		t.Fatalf("%d faces left staged after finish", got)
	}
	rec := cd.customers["alice@example.com"]
	if rec.Name != "Alice S" || len(rec.Orders) != 1 {
		t.Fatalf("record = %+v, want the new name and the kept order history", rec)
	}
	if _, err := os.Stat(cd.customersFilePath()); err != nil {
		t.Fatalf("customers.json not written: %v", err)
	}
}

func TestFinishRegistrationWithoutVisionLeavesFacesStaged(t *testing.T) {
	cd := newTestDetector(t)
	stageTestFace(t, cd, "Alice", "alice@example.com", 0)

	if _, err := cd.finishRegistration(context.Background(), "alice@example.com"); err == nil {
		t.Fatal("finishRegistration without a vision service succeeded, want an error")
	}
	pending, _ := cd.pendingDir("alice@example.com")
	if got := countFiles(t, pending); got != 1 {
		t.Fatalf("staged faces = %d, want the capture left staged", got)
	}
	if len(cd.customers) != 0 {
		t.Fatal("a failed finish saved a customer record")
	}
}

func TestFrequentOrdersDistinguishesBeansAndFulfillment(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }

	got := frequentOrders([]orderHistoryEntry{
		{Drink: "lungo", Beans: "light_roast", Fulfillment: "pickup", At: at(0)},
		{Drink: "lungo", Beans: "regular", Fulfillment: "pickup", At: at(1)},
		{Drink: "espresso", At: at(2)}, // legacy regular espresso, legacy pickup
		{Drink: "espresso", Beans: "regular", Fulfillment: "pickup", At: at(3)},
	})
	want := []frequentOrder{
		{drinkChoice{"espresso", "regular", "pickup"}, 2},
		{drinkChoice{"lungo", "regular", "pickup"}, 1},
		{drinkChoice{"lungo", "light_roast", "pickup"}, 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("frequentOrders = %+v, want %+v", got, want)
	}

	got = frequentOrders([]orderHistoryEntry{
		{Drink: "latte", Beans: "regular", Fulfillment: "delivery", At: at(0)},
		{Drink: "latte", Beans: "regular", Fulfillment: "delivery", At: at(1)},
		{Drink: "latte", Beans: "regular", Fulfillment: "pickup", At: at(2)},
	})
	want = []frequentOrder{
		{drinkChoice{"latte", "regular", "delivery"}, 2},
		{drinkChoice{"latte", "regular", "pickup"}, 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("frequentOrders = %+v, want %+v", got, want)
	}
}

func TestFrequentOrdersThreshold(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }

	got := frequentOrders([]orderHistoryEntry{
		{Drink: "espresso", Beans: "regular", Fulfillment: "pickup", At: at(0)},
		{Drink: "espresso", Beans: "regular", Fulfillment: "pickup", At: at(1)},
		{Drink: "espresso", Beans: "regular", Fulfillment: "pickup", At: at(2)},
		{Drink: "espresso", Beans: "regular", Fulfillment: "pickup", At: at(3)},
		{Drink: "lungo", Beans: "regular", Fulfillment: "pickup", At: at(4)},
		{Drink: "lungo", Beans: "regular", Fulfillment: "pickup", At: at(5)},
		{Drink: "latte", Beans: "regular", Fulfillment: "delivery", At: at(6)},
		{Drink: "iced_coffee", Beans: "regular", Fulfillment: "pickup", At: at(7)},
	})
	want := []frequentOrder{
		{drinkChoice{"espresso", "regular", "pickup"}, 4},
		{drinkChoice{"lungo", "regular", "pickup"}, 2},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("frequentOrders = %+v, want %+v", got, want)
	}
}

func TestFrequentOrdersFallsBackBelowThreshold(t *testing.T) {
	t0 := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }

	got := frequentOrders([]orderHistoryEntry{
		{Drink: "espresso", Beans: "regular", Fulfillment: "pickup", At: at(0)},
		{Drink: "lungo", Beans: "regular", Fulfillment: "pickup", At: at(1)},
		{Drink: "latte", Beans: "regular", Fulfillment: "delivery", At: at(2)},
		{Drink: "iced_coffee", Beans: "regular", Fulfillment: "pickup", At: at(3)},
		{Drink: "iced_latte", Beans: "regular", Fulfillment: "pickup", At: at(4)},
	})
	want := []frequentOrder{{drinkChoice{"iced_latte", "regular", "pickup"}, 1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("frequentOrders = %+v, want only the most recent 1x choice: %+v", got, want)
	}
}

func TestUsualKeepsLegacyDecafID(t *testing.T) {
	cd := newTestDetector(t)
	dir, _ := cd.customerDir("alice@example.com")
	cd.customers["alice@example.com"] = &customerRecord{Name: "Alice", Email: "alice@example.com", ImageDir: dir}

	if _, err := cd.recordOrder("alice@example.com", "decaf", "", ""); err != nil {
		t.Fatal(err)
	}
	if got := cd.customers["alice@example.com"].Orders[0]; got.Drink != "espresso" || got.Beans != "decaf" || got.Fulfillment != "pickup" {
		t.Errorf("recorded %+v, want espresso with decaf beans and pickup fulfillment", got)
	}
	res, err := cd.getUsual("alice@example.com")
	if err != nil {
		t.Fatal(err)
	}
	usuals, _ := res["usuals"].([]map[string]any)
	if len(usuals) != 1 || usuals[0]["drink"] != "decaf" || usuals[0]["beans"] != "decaf" || usuals[0]["fulfillment"] != "pickup" {
		t.Errorf("usuals = %v, want a single drink decaf (legacy id), beans decaf, pickup", usuals)
	}

	for range 2 {
		if _, err := cd.recordOrder("alice@example.com", "lungo", "light_roast", "delivery"); err != nil {
			t.Fatal(err)
		}
	}
	res, _ = cd.getUsual("alice@example.com")
	usuals, _ = res["usuals"].([]map[string]any)
	if len(usuals) != 2 ||
		usuals[0]["drink"] != "lungo" || usuals[0]["beans"] != "light_roast" || usuals[0]["fulfillment"] != "delivery" ||
		usuals[1]["drink"] != "decaf" || usuals[1]["beans"] != "decaf" || usuals[1]["fulfillment"] != "pickup" {
		t.Errorf("usuals = %v, want lungo/light_roast/delivery x2 then decaf/decaf/pickup x1", usuals)
	}
}

type blockingStatusSource struct {
	calls    atomic.Int32
	release  chan struct{}
	ctxEnded atomic.Bool
}

func newBlockingStatusSource() *blockingStatusSource {
	return &blockingStatusSource{release: make(chan struct{})}
}

func (b *blockingStatusSource) identify(ctx context.Context) map[string]any {
	n := b.calls.Add(1)
	select {
	case <-b.release:
	case <-ctx.Done():
		b.ctxEnded.Store(true)
		return map[string]any{"recognized": false}
	}
	return map[string]any{"recognized": true, "call": n}
}

func TestStatusRunsOneIdentificationForConcurrentPollers(t *testing.T) {
	cd := newTestDetector(t)
	src := newBlockingStatusSource()
	cd.statusSource = src.identify

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			if _, err := cd.Status(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("Status err = %v, want deadline exceeded", err)
			}
		})
	}
	wg.Wait()
	if got := src.calls.Load(); got != 1 {
		t.Fatalf("identifications = %d, want 1", got)
	}

	close(src.release)
	res, err := cd.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res["call"] != int32(1) || src.calls.Load() != 1 {
		t.Fatalf("Status = %v after %d identifications, want call 1 after 1", res, src.calls.Load())
	}
	if src.ctxEnded.Load() {
		t.Fatal("refresh context ended when its callers gave up")
	}
}

func TestStatusReusesRecentResult(t *testing.T) {
	cd := newTestDetector(t)
	src := newBlockingStatusSource()
	close(src.release)
	cd.statusSource = src.identify
	now := time.Unix(1000, 0)
	cd.now = func() time.Time { return now }

	ctx := context.Background()
	if _, err := cd.Status(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(statusMaxAge - time.Millisecond)
	if res, _ := cd.Status(ctx); res["call"] != int32(1) {
		t.Fatalf("within max age Status = %v, want the cached call 1", res)
	}
	now = now.Add(time.Millisecond)
	if res, _ := cd.Status(ctx); res["call"] != int32(2) {
		t.Fatalf("at max age Status = %v, want a fresh call 2", res)
	}
}

func TestCloseCancelsStatusRefresh(t *testing.T) {
	cd := newTestDetector(t)
	cd.closeCtx, cd.closeCancel = context.WithCancel(context.Background())
	src := newBlockingStatusSource()
	cd.statusSource = src.identify

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := cd.Status(ctx); err == nil {
		t.Fatal("Status returned before the refresh finished")
	}
	if err := cd.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	res, err := cd.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !src.ctxEnded.Load() || res["recognized"] != false {
		t.Fatalf("after Close: refresh ctx ended = %v, Status = %v; want true, recognized false", src.ctxEnded.Load(), res)
	}
}

func TestLoadCustomersRefusesAnUnparsableFile(t *testing.T) {
	cd := newTestDetector(t)
	corrupt := []byte(`{"alice@example.com": {"name": "Alice"`)
	if err := os.WriteFile(cd.customersFilePath(), corrupt, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := cd.loadCustomers(); err == nil {
		t.Fatal("loadCustomers accepted a truncated file, want an error")
	}
	got, err := os.ReadFile(cd.customersFilePath())
	if err != nil || string(got) != string(corrupt) {
		t.Fatalf("customers.json changed after a failed load: %q, %v", got, err)
	}
}

func TestLoadCustomersTreatsAMissingFileAsEmpty(t *testing.T) {
	cd := newTestDetector(t)
	if err := cd.loadCustomers(); err != nil {
		t.Fatalf("loadCustomers on a fresh data_dir: %v", err)
	}
	if len(cd.customers) != 0 {
		t.Fatalf("got %d customers, want 0", len(cd.customers))
	}
}

func TestSaveCustomersRoundTripsAndLeavesNoTempFiles(t *testing.T) {
	cd := newTestDetector(t)
	cd.customers["alice@example.com"] = &customerRecord{Name: "Alice", Email: "alice@example.com"}

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := cd.saveCustomers(); err != nil {
				t.Errorf("saveCustomers: %v", err)
			}
		})
	}
	wg.Wait()

	reloaded := newTestDetector(t)
	reloaded.dataDir = cd.dataDir
	if err := reloaded.loadCustomers(); err != nil {
		t.Fatalf("reloading after concurrent saves: %v", err)
	}
	if rec := reloaded.customers["alice@example.com"]; rec == nil || rec.Name != "Alice" {
		t.Fatalf("reloaded record = %+v, want Alice", rec)
	}
	tmps, err := filepath.Glob(filepath.Join(cd.dataDir, "customers.json.*.tmp"))
	if err != nil || len(tmps) != 0 {
		t.Fatalf("temp files left behind: %v, %v", tmps, err)
	}
}

func TestNewCustomerDetectorCreatesKnownFacesWithoutVision(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	deps := resource.Dependencies{camera.Named("cam"): inject.NewCamera("cam")}
	conf := resource.Config{
		Name:                "detector",
		API:                 generic.API,
		Model:               Model,
		ConvertedAttributes: &Config{CameraName: "cam", VisionServiceName: "face-id", DataDir: dataDir},
	}

	res, err := newCustomerDetector(context.Background(), deps, conf, logging.NewTestLogger(t))
	if err != nil {
		t.Fatalf("newCustomerDetector: %v", err)
	}
	t.Cleanup(func() { _ = res.Close(context.Background()) })

	info, err := os.Stat(filepath.Join(dataDir, knownFacesDir))
	if err != nil || !info.IsDir() {
		t.Fatalf("known_faces missing after construction without a vision service: %v", err)
	}
}
