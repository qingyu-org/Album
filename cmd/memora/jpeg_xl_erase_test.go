package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The gallery draws a JPEG copy beside a JPEG XL original, and that copy is
// what a visitor downloads as the picture. A location erase that cleaned only
// the .jxl would leave the coordinates in the copy the viewer serves, so both
// have to be cleaned before the task may report success.
func TestErasingAJXLPhotoCleansItsViewerCopy(t *testing.T) {
	ffmpeg, exiftool, raw := jxlFixtureWithLocation(t)
	app := newTestApp(t)
	app.cfg.FFmpeg = ffmpeg
	app.cfg.ExifTool = exiftool
	const key = "photos/wall.jxl"
	if _, err := app.storage.Create(context.Background(), key, raw, "image/jxl"); err != nil {
		t.Fatal(err)
	}
	if err := app.processPhoto(context.Background(), &Task{ID: 1, Payload: map[string]any{"type": "photo", "storageKey": key}}); err != nil {
		t.Fatalf("processPhoto: %v", err)
	}

	var photoID, originalURL string
	if err := app.db.QueryRow(`SELECT id,original_url FROM photos WHERE storage_key=?`, key).Scan(&photoID, &originalURL); err != nil {
		t.Fatal(err)
	}
	displayKey := key + ".jpeg"
	displayBefore, err := app.storage.Get(context.Background(), displayKey)
	if err != nil {
		t.Fatalf("the viewer copy is missing: %v", err)
	}
	if !hasLocationIn(t, exiftool, displayBefore, ".jpeg") {
		t.Fatal("the fixture's viewer copy has no location to erase")
	}
	var revisionBefore string
	if err := app.db.QueryRow(`SELECT last_modified FROM photos WHERE id=?`, photoID).Scan(&revisionBefore); err != nil {
		t.Fatal(err)
	}

	if err := app.erasePhotoLocation(context.Background(), photoID, key, raw); err != nil {
		t.Fatalf("erasePhotoLocation: %v", err)
	}

	originalAfter, err := app.storage.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	displayAfter, err := app.storage.Get(context.Background(), displayKey)
	if err != nil {
		t.Fatal(err)
	}
	if hasLocationIn(t, exiftool, originalAfter, ".jxl") {
		t.Fatal("the JPEG XL original kept its location")
	}
	if hasLocationIn(t, exiftool, displayAfter, ".jpeg") {
		t.Fatal("the viewer copy kept the location the original lost")
	}
	// Non-location metadata still belongs to the photo.
	tags, err := readExifContext(context.Background(), exiftool, displayAfter, ".jpeg")
	if err != nil {
		t.Fatal(err)
	}
	if got := exifText(tags["Make"]); got != "TestCam" {
		t.Fatalf("viewer copy Make = %q, want TestCam", got)
	}

	var revisionAfter string
	if err := app.db.QueryRow(`SELECT last_modified FROM photos WHERE id=?`, photoID).Scan(&revisionAfter); err != nil {
		t.Fatal(err)
	}
	if revisionAfter == revisionBefore {
		t.Fatalf("the erase kept the revision %q", revisionBefore)
	}
	if _, err := time.Parse(time.RFC3339Nano, revisionAfter); err != nil {
		t.Fatalf("revision %q is not a timestamp: %v", revisionAfter, err)
	}
	if originalURL == "" {
		t.Fatal("the photo has no viewer address")
	}

	for _, path := range []string{
		"/image/" + key,
		"/image/" + displayKey,
		"/storage/" + displayKey,
	} {
		response := httptest.NewRecorder()
		app.ServeHTTP(response, anonymous(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", path, response.Code)
		}
		if cache := response.Header().Get("Cache-Control"); cache != "private, no-store" {
			t.Fatalf("%s cache-control = %q, want private, no-store", path, cache)
		}
	}
}

// The upload queue erases metadata before creating the JPEG XL viewer copy;
// that path must not recreate a copy carrying the original GPS tags.
func TestAnErasedJXLUploadCreatesACleanViewerCopy(t *testing.T) {
	ffmpeg, exiftool, raw := jxlFixtureWithLocation(t)
	app := newTestApp(t)
	app.cfg.FFmpeg = ffmpeg
	app.cfg.ExifTool = exiftool
	const key = "photos/upload-gps.jxl"
	if _, err := app.storage.Create(context.Background(), key, raw, "image/jxl"); err != nil {
		t.Fatal(err)
	}
	if err := app.processPhoto(context.Background(), &Task{ID: 1, Payload: map[string]any{
		"type":          "photo",
		"storageKey":    key,
		"eraseLocation": true,
	}}); err != nil {
		t.Fatalf("processPhoto: %v", err)
	}

	display, err := app.storage.Get(context.Background(), key+".jpeg")
	if err != nil {
		t.Fatalf("viewer copy is missing: %v", err)
	}
	if hasLocationIn(t, exiftool, display, ".jpeg") {
		t.Fatal("the viewer copy created by an erased upload kept the location")
	}
}

func hasLocationIn(t *testing.T, exiftool string, data []byte, ext string) bool {
	t.Helper()
	tags, err := readExifContext(context.Background(), exiftool, data, ext)
	if err != nil {
		t.Fatalf("read metadata: %v", err)
	}
	return hasLocationMetadata(tags)
}

// jxlFixtureWithLocation builds a JPEG XL that carries a GPS position and the
// camera Make, so the display copy made from it has both too.
func jxlFixtureWithLocation(t *testing.T) (ffmpeg, exiftool string, raw []byte) {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not available")
	}
	exiftool, err = exec.LookPath("exiftool")
	if err != nil {
		t.Skip("exiftool is not available")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "gps.jpg")
	writeTestJPEG(t, source, 64, 48)
	if out, err := exec.Command(exiftool, "-overwrite_original", "-quiet",
		"-GPSLatitude=31.2", "-GPSLongitude=121.4",
		"-GPSLatitudeRef=N", "-GPSLongitudeRef=E", "-Make=TestCam", source).CombinedOutput(); err != nil {
		t.Fatalf("prepare the original: %v: %s", err, out)
	}
	jxl := filepath.Join(dir, "wall.jxl")
	if out, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-y",
		"-i", source, "-map_metadata", "0", "-c:v", "libjxl", jxl).CombinedOutput(); err != nil {
		t.Fatalf("encode JPEG XL: %v: %s", err, out)
	}
	raw, err = os.ReadFile(jxl)
	if err != nil {
		t.Fatal(err)
	}
	if !hasLocationIn(t, exiftool, raw, ".jxl") {
		t.Skip("this ffmpeg build did not carry the location into the JPEG XL")
	}
	return ffmpeg, exiftool, raw
}

// If the cleaned viewer copy cannot be stored, the task must fail instead of
// recording a photo whose location is gone from the row but still present in
// the file a visitor downloads.
type failingViewerCopyStorage struct{ Storage }

func (s failingViewerCopyStorage) Create(ctx context.Context, key string, data []byte, contentType string) (Object, error) {
	if strings.HasSuffix(key, ".jxl.jpeg") {
		return Object{}, errors.New("viewer copy write failed")
	}
	return s.Storage.Create(ctx, key, data, contentType)
}

func TestAFailedViewerCopyCleanupFailsTheErase(t *testing.T) {
	ffmpeg, exiftool, raw := jxlFixtureWithLocation(t)
	app := newTestApp(t)
	app.cfg.FFmpeg = ffmpeg
	app.cfg.ExifTool = exiftool
	const key = "photos/wall.jxl"
	if _, err := app.storage.Create(context.Background(), key, raw, "image/jxl"); err != nil {
		t.Fatal(err)
	}
	if err := app.processPhoto(context.Background(), &Task{ID: 1, Payload: map[string]any{"type": "photo", "storageKey": key}}); err != nil {
		t.Fatalf("processPhoto: %v", err)
	}
	var photoID, before string
	if err := app.db.QueryRow(`SELECT id,last_modified FROM photos WHERE storage_key=?`, key).Scan(&photoID, &before); err != nil {
		t.Fatal(err)
	}

	app.storage = failingViewerCopyStorage{Storage: app.storage}
	if err := app.erasePhotoLocation(context.Background(), photoID, key, raw); err == nil {
		t.Fatal("an erase whose viewer copy could not be stored was reported as done")
	}
	var after string
	if err := app.db.QueryRow(`SELECT last_modified FROM photos WHERE id=?`, photoID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("the failed erase advanced the revision from %q to %q", before, after)
	}
}

func processedJXLApp(t *testing.T) (*App, string, []byte) {
	t.Helper()
	ffmpeg, exiftool, raw := jxlFixtureWithLocation(t)
	app := newTestApp(t)
	app.cfg.FFmpeg = ffmpeg
	app.cfg.ExifTool = exiftool
	const key = "photos/wall.jxl"
	if _, err := app.storage.Create(context.Background(), key, raw, "image/jxl"); err != nil {
		t.Fatal(err)
	}
	if err := app.processPhoto(context.Background(), &Task{ID: 1, Payload: map[string]any{"type": "photo", "storageKey": key}}); err != nil {
		t.Fatalf("processPhoto: %v", err)
	}
	return app, key, raw
}

func jxlPhotoID(t *testing.T, app *App, key string) string {
	t.Helper()
	var id string
	if err := app.db.QueryRow(`SELECT id FROM photos WHERE storage_key=?`, key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// A viewer copy may already be gone when the erase runs. The erase must still
// update the location and revision, rebuilding the copy from the cleaned
// original so the row's address keeps working.
func TestErasingRecreatesAMissingJXLViewerCopy(t *testing.T) {
	app, key, raw := processedJXLApp(t)
	exiftool := app.cfg.ExifTool
	photoID := jxlPhotoID(t, app, key)
	displayKey := key + ".jpeg"
	if err := app.storage.Delete(context.Background(), displayKey); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := app.db.QueryRow(`SELECT last_modified FROM photos WHERE id=?`, photoID).Scan(&before); err != nil {
		t.Fatal(err)
	}

	if err := app.erasePhotoLocation(context.Background(), photoID, key, raw); err != nil {
		t.Fatalf("erasePhotoLocation: %v", err)
	}
	display, err := app.storage.Get(context.Background(), displayKey)
	if err != nil {
		t.Fatalf("the viewer copy was not rebuilt: %v", err)
	}
	if hasLocationIn(t, exiftool, display, ".jpeg") {
		t.Fatal("the rebuilt viewer copy kept the location")
	}
	var after string
	if err := app.db.QueryRow(`SELECT last_modified FROM photos WHERE id=?`, photoID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after == before {
		t.Fatalf("the erase kept the revision %q", before)
	}
}

// Without the media tools the copy cannot be rebuilt, but a missing object
// must not block the location erase forever.
func TestErasingAMissingJXLViewerCopyWithoutRebuildStillCompletes(t *testing.T) {
	app, key, raw := processedJXLApp(t)
	photoID := jxlPhotoID(t, app, key)
	displayKey := key + ".jpeg"
	if err := app.storage.Delete(context.Background(), displayKey); err != nil {
		t.Fatal(err)
	}
	app.cfg.FFmpeg = ""
	var before string
	if err := app.db.QueryRow(`SELECT last_modified, latitude FROM photos WHERE id=?`, photoID).Scan(&before, new(any)); err != nil {
		t.Fatal(err)
	}

	if err := app.erasePhotoLocation(context.Background(), photoID, key, raw); err != nil {
		t.Fatalf("a missing viewer copy blocked the erase: %v", err)
	}
	var latitude any
	var after string
	if err := app.db.QueryRow(`SELECT last_modified, latitude FROM photos WHERE id=?`, photoID).Scan(&after, &latitude); err != nil {
		t.Fatal(err)
	}
	if latitude != nil {
		t.Fatalf("latitude = %v, want NULL", latitude)
	}
	if after == before {
		t.Fatalf("the erase kept the revision %q", before)
	}
	if _, err := app.storage.Get(context.Background(), displayKey); !errors.Is(err, ErrStorageNotFound) {
		t.Fatalf("viewer copy read error = %v, want ErrStorageNotFound", err)
	}
}

// A provider failure that is not a definite missing object must still fail the
// task rather than silently completing the erase.
type failingViewerCopyReadStorage struct{ Storage }

func (s failingViewerCopyReadStorage) Get(ctx context.Context, key string) ([]byte, error) {
	if strings.HasSuffix(key, ".jxl.jpeg") {
		return nil, errors.New("permission denied")
	}
	return s.Storage.Get(ctx, key)
}

func TestANonMissingViewerCopyReadErrorFailsTheErase(t *testing.T) {
	app, key, raw := processedJXLApp(t)
	photoID := jxlPhotoID(t, app, key)
	var before string
	if err := app.db.QueryRow(`SELECT last_modified FROM photos WHERE id=?`, photoID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	app.storage = failingViewerCopyReadStorage{Storage: app.storage}

	if err := app.erasePhotoLocation(context.Background(), photoID, key, raw); err == nil {
		t.Fatal("a permission error was treated as a missing viewer copy")
	}
	var after string
	if err := app.db.QueryRow(`SELECT last_modified FROM photos WHERE id=?`, photoID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("the failed erase advanced the revision from %q to %q", before, after)
	}
}
