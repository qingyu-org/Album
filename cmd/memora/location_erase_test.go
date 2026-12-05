package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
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
	app := &App{storage: &staleRewriteStorage{kept: []byte("old bytes")}, logs: NewLogBuffer()}
	if err := app.storeVerifiedOriginal(context.Background(), "photos/photo.jpg", []byte("erased bytes")); err == nil {
		t.Fatal("a rewrite the provider did not keep was reported as done")
	}
}
