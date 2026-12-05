package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A location can live outside EXIF's GPS block: editors write it into XMP, and
// IPTC's extended schema nests it under LocationCreated/LocationShown. Erasing
// only the five EXIF tags leaves those behind, and "Download original" then
// hands out the coordinates the person thought they had removed.
func TestLocationErasureRemovesNestedXMPCoordinates(t *testing.T) {
	exiftool, err := exec.LookPath("exiftool")
	if err != nil {
		t.Skip("exiftool is not available")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "photo.jpg")
	writeTestJPEG(t, source, 8, 8)
	if out, err := exec.Command(exiftool, "-overwrite_original", "-quiet",
		"-GPSLatitude=31.2", "-GPSLongitude=121.4",
		"-GPSLatitudeRef=N", "-GPSLongitudeRef=E",
		"-XMP-iptcExt:LocationCreatedGPSLatitude=31.2",
		"-XMP-iptcExt:LocationCreatedGPSLongitude=121.4",
		"-XMP-iptcExt:LocationShownGPSLatitude=31.2",
		"-XMP-iptcExt:LocationShownGPSLongitude=121.4",
		source).CombinedOutput(); err != nil {
		t.Fatalf("prepare the original: %v: %s", err, out)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if tags, err := readExifContext(context.Background(), exiftool, data, ".jpg"); err != nil || !hasLocationMetadata(tags) {
		t.Fatalf("the fixture has no readable location: %v", err)
	}

	app := &App{cfg: Config{ExifTool: exiftool}, logs: NewLogBuffer()}
	updated, err := app.eraseLocationMetadata(context.Background(), "photos/photo.jpg", data)
	if err != nil {
		t.Fatalf("eraseLocationMetadata: %v", err)
	}

	tags, err := readExifContext(context.Background(), exiftool, updated, ".jpg")
	if err != nil {
		t.Fatal(err)
	}
	if hasLocationMetadata(tags) {
		t.Fatalf("a GPS tag survived the erasure: %v", tags)
	}
}

// Erasing a location from a photo that has none should not rewrite the file:
// the bytes are the original, and the caller stores them again only when they
// actually changed.
func TestLocationErasureLeavesACleanOriginalAlone(t *testing.T) {
	exiftool, err := exec.LookPath("exiftool")
	if err != nil {
		t.Skip("exiftool is not available")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "photo.jpg")
	writeTestJPEG(t, source, 8, 8)
	if out, err := exec.Command(exiftool, "-overwrite_original", "-quiet", "-Make=TestCam", source).CombinedOutput(); err != nil {
		t.Fatalf("prepare the original: %v: %s", err, out)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}

	app := &App{cfg: Config{ExifTool: exiftool}, logs: NewLogBuffer()}
	updated, err := app.eraseLocationMetadata(context.Background(), "photos/photo.jpg", data)
	if err != nil {
		t.Fatalf("eraseLocationMetadata: %v", err)
	}
	if !bytes.Equal(updated, data) {
		t.Fatal("an upload without a location was rewritten")
	}
}

// The database copy of the metadata is what the interface reads, so it has to
// lose the same coordinates the file loses, including the nested ones.
func TestStripGPSRemovesEveryGroup(t *testing.T) {
	exif := map[string]any{
		"Title":                      "Holiday",
		"GPSLatitude":                31.2,
		"GPSLongitude":               121.4,
		"GPSCoordinates":             "31.2 121.4",
		"GPSImgDirection":            90,
		"LocationCreatedGPSLatitude": 31.2,
		"LocationShownGPSLongitude":  121.4,
		"LocationCreatedCity":        "Shanghai",
		"DateTimeOriginal":           "2024:05:06 07:08:09",
	}
	stripGPS(exif)
	for _, gone := range []string{"GPSLatitude", "GPSLongitude", "GPSCoordinates", "GPSImgDirection", "LocationCreatedGPSLatitude", "LocationShownGPSLongitude"} {
		if _, ok := exif[gone]; ok {
			t.Fatalf("%s was left in the stored metadata", gone)
		}
	}
	for _, kept := range []string{"Title", "LocationCreatedCity", "DateTimeOriginal"} {
		if _, ok := exif[kept]; !ok {
			t.Fatalf("%s was removed with the coordinates", kept)
		}
	}
}

// A provider can acknowledge a write and still read back the old bytes. The
// task must fail in that case: the row would otherwise say the location was
// removed while the downloadable original kept it.
type staleRewriteStorage struct{ kept []byte }

func (s *staleRewriteStorage) Create(context.Context, string, []byte, string) (Object, error) {
	return Object{}, nil
}
func (s *staleRewriteStorage) Get(context.Context, string) ([]byte, error) {
	return s.kept, nil
}
func (s *staleRewriteStorage) Delete(context.Context, string) error { return nil }
func (s *staleRewriteStorage) Meta(context.Context, string) (Object, error) {
	return Object{}, nil
}
func (s *staleRewriteStorage) PublicURL(string) string { return "" }
func (s *staleRewriteStorage) SignedURL(context.Context, string, string) (string, error) {
	return "", nil
}
func (s *staleRewriteStorage) Prefix() string { return "" }

func TestARewriteStorageDidNotKeepFailsTheTask(t *testing.T) {
	app := newTestApp(t)
	app.storage = &staleRewriteStorage{kept: []byte("old bytes")}
	if err := app.storeVerifiedOriginal(context.Background(), "photos/photo.jpg", []byte("erased bytes")); err == nil {
		t.Fatal("a rewrite the provider did not keep was reported as done")
	}
}

// The revision a download address carries has to change on every rewrite.
// Whole-second timestamps are not enough: an upload erase and a manual one can
// land in the same second, and the second address would then still name the
// bytes from before.
func TestRevisionTimestampDistinguishesRewritesWithinASecond(t *testing.T) {
	base := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	first := revisionTimestamp(base)
	second := revisionTimestamp(base.Add(time.Microsecond))
	if first == second {
		t.Fatalf("two rewrites in one second share the revision %q", first)
	}
}

func TestEveryEraseAdvancesTheOriginalRevision(t *testing.T) {
	exiftool, err := exec.LookPath("exiftool")
	if err != nil {
		t.Skip("exiftool is not available")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "photo.jpg")
	writeTestJPEG(t, source, 8, 8)
	if out, err := exec.Command(exiftool, "-overwrite_original", "-quiet",
		"-GPSLatitude=31.2", "-GPSLongitude=121.4",
		"-GPSLatitudeRef=N", "-GPSLongitudeRef=E", source).CombinedOutput(); err != nil {
		t.Fatalf("prepare the original: %v: %s", err, out)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}

	app := newTestApp(t)
	app.cfg.ExifTool = exiftool
	const key = "photos/gps.jpg"
	if _, err := app.storage.Create(context.Background(), key, data, "image/jpeg"); err != nil {
		t.Fatal(err)
	}
	insertAccessPhoto(t, app, "gps", map[string]string{"storage_key": key})
	if _, err := app.db.Exec(`UPDATE photos SET last_modified=? WHERE id='gps'`, "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}

	readRevision := func() string {
		var value string
		if err := app.db.QueryRow(`SELECT last_modified FROM photos WHERE id='gps'`).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}

	if err := app.erasePhotoLocation(context.Background(), "gps", key, data); err != nil {
		t.Fatalf("first erase: %v", err)
	}
	first := readRevision()
	if first == "2026-01-01T00:00:00Z" {
		t.Fatal("the first erase did not advance the revision")
	}
	if _, err := time.Parse(time.RFC3339Nano, first); err != nil {
		t.Fatalf("first revision %q is not a timestamp: %v", first, err)
	}

	stored, err := app.storage.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.erasePhotoLocation(context.Background(), "gps", key, stored); err != nil {
		t.Fatalf("second erase: %v", err)
	}
	second := readRevision()
	if second == first {
		t.Fatalf("a second rewrite kept the revision %q", first)
	}
	if _, err := time.Parse(time.RFC3339Nano, second); err != nil {
		t.Fatalf("second revision %q is not a timestamp: %v", second, err)
	}
}
