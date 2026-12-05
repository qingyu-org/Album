package main

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixedModTimeStorage reports the same whole-second modification time for every
// object, which is what a provider may do when an original is overwritten
// within one second. The photo row must not use that time as its revision when
// the erase actually rewrote the file.
type fixedModTimeStorage struct {
	Storage
	modTime time.Time
}

func (s fixedModTimeStorage) Meta(ctx context.Context, key string) (Object, error) {
	object, err := s.Storage.Meta(ctx, key)
	if err != nil {
		return object, err
	}
	object.ModTime = s.modTime
	return object, nil
}

func gpsJPEG(t *testing.T) []byte {
	t.Helper()
	exiftool, err := exec.LookPath("exiftool")
	if err != nil {
		t.Skip("exiftool is not available")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "gps.jpg")
	writeTestJPEG(t, source, 64, 48)
	if out, err := exec.Command(exiftool, "-overwrite_original", "-quiet",
		"-GPSLatitude=31.2", "-GPSLongitude=121.4",
		"-GPSLatitudeRef=N", "-GPSLongitudeRef=E", source).CombinedOutput(); err != nil {
		t.Fatalf("prepare the original: %v: %s", err, out)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func photoRowRevision(t *testing.T, app *App, key string) string {
	t.Helper()
	var revision string
	if err := app.db.QueryRow(`SELECT last_modified FROM photos WHERE storage_key=?`, key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return revision
}

// An upload erase rewrites the original before the row is written. The
// provider's object time is truncated to a whole second and can be the same
// for the old and new bytes, so the row has to carry the rewrite time instead;
// otherwise the download address keeps pointing at the old file.
func TestAnUploadEraseWritesASubSecondRevision(t *testing.T) {
	exiftool, err := exec.LookPath("exiftool")
	if err != nil {
		t.Skip("exiftool is not available")
	}
	data := gpsJPEG(t)
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not available")
	}
	app := newTestApp(t)
	app.cfg.FFmpeg = ffmpeg
	app.cfg.ExifTool = exiftool
	const key = "photos/upload-gps.jpg"
	if _, err := app.storage.Create(context.Background(), key, data, "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	objectTime := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	app.storage = fixedModTimeStorage{Storage: app.storage, modTime: objectTime}

	task := &Task{ID: 1, Payload: map[string]any{
		"type":          "photo",
		"storageKey":    key,
		"eraseLocation": true,
	}}
	if err := app.processPhoto(context.Background(), task); err != nil {
		t.Fatalf("processPhoto: %v", err)
	}

	revision := photoRowRevision(t, app, key)
	if revision == objectTime.Format(time.RFC3339) {
		t.Fatalf("the erased upload kept the object's whole-second time %q", revision)
	}
	if !strings.Contains(revision, ".") {
		t.Fatalf("revision %q has no sub-second part", revision)
	}
	if _, err := time.Parse(time.RFC3339Nano, revision); err != nil {
		t.Fatalf("revision %q is not a timestamp: %v", revision, err)
	}

	// The address a download uses is the key plus this revision; it must not be
	// the one the old whole-second time would have produced.
	address := "/image/" + key + "?v=" + url.QueryEscape(revision)
	oldAddress := "/image/" + key + "?v=" + url.QueryEscape(objectTime.Format(time.RFC3339))
	if address == oldAddress {
		t.Fatalf("the download address did not change: %s", address)
	}

	stored, err := app.storage.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if hasLocationIn(t, exiftool, stored, ".jpg") {
		t.Fatal("the rewritten upload kept its location")
	}
}

// An ordinary upload has no rewrite to report, so its row keeps the object's
// modification time as before.
func TestAnOrdinaryUploadKeepsTheObjectTime(t *testing.T) {
	data := gpsJPEG(t)
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not available")
	}
	app := newTestApp(t)
	app.cfg.FFmpeg = ffmpeg
	const key = "photos/ordinary.jpg"
	if _, err := app.storage.Create(context.Background(), key, data, "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	objectTime := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	app.storage = fixedModTimeStorage{Storage: app.storage, modTime: objectTime}

	task := &Task{ID: 1, Payload: map[string]any{
		"type":       "photo",
		"storageKey": key,
	}}
	if err := app.processPhoto(context.Background(), task); err != nil {
		t.Fatalf("processPhoto: %v", err)
	}
	if revision := photoRowRevision(t, app, key); revision != objectTime.Format(time.RFC3339) {
		t.Fatalf("ordinary upload revision = %q, want %q", revision, objectTime.Format(time.RFC3339))
	}
}
