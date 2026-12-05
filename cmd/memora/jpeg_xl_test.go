package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// makeJPEGXL writes a small still JPEG XL the test can upload. The command
// needs an FFmpeg built with libjxl, which is what the container image ships.
func makeJPEGXL(t *testing.T, ffmpeg, path string) {
	t.Helper()
	cmd := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=size=64x48:rate=1",
		"-frames:v", "1", "-c:v", "libjxl", path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg cannot write JPEG XL: %v: %s", err, output)
	}
}

// A JPEG XL upload keeps its original and gets a JPEG beside it for the
// gallery, because a browser that cannot draw .jxl would otherwise show a
// broken photo. Download original must still find the .jxl in storage.
func TestJPEGXLUploadKeepsTheOriginalAndStoresADisplayJPEG(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not available")
	}
	exiftool, err := exec.LookPath("exiftool")
	if err != nil {
		t.Skip("exiftool is not available")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "wall.jxl")
	makeJPEGXL(t, ffmpeg, source)
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}

	app := newTestApp(t)
	app.cfg.FFmpeg = ffmpeg
	app.cfg.ExifTool = exiftool
	const key = "photos/wall.jxl"
	if _, err := app.storage.Create(context.Background(), key, raw, "image/jxl"); err != nil {
		t.Fatal(err)
	}

	processed, err := app.preprocessPhoto(context.Background(), key, raw)
	if err != nil {
		t.Fatalf("preprocessPhoto: %v", err)
	}
	if processed.jpegKey != "" {
		t.Fatalf("the original was replaced by a JPEG: %q", processed.jpegKey)
	}
	if processed.displayKey != key+".jpeg" {
		t.Fatalf("display key = %q, want %q", processed.displayKey, key+".jpeg")
	}
	if processed.object.Key != key {
		t.Fatalf("stored object = %q, want the original %q", processed.object.Key, key)
	}
	if processed.width != 64 || processed.height != 48 {
		t.Fatalf("dimensions = %dx%d, want 64x48", processed.width, processed.height)
	}
	if !bytes.HasPrefix(processed.image, []byte{0xFF, 0xD8}) {
		t.Fatal("the display copy is not a JPEG")
	}

	// The original is still downloadable and the derived copy really is stored.
	if stored, err := app.storage.Get(context.Background(), key); err != nil || !bytes.Equal(stored, raw) {
		t.Fatalf("the original was not kept: %v", err)
	}
	derived, err := app.storage.Get(context.Background(), processed.displayKey)
	if err != nil {
		t.Fatalf("the display copy was not stored: %v", err)
	}
	if len(derived) == 0 || !bytes.HasPrefix(derived, []byte{0xFF, 0xD8}) {
		t.Fatalf("the display copy is not a JPEG: %d bytes", len(derived))
	}
	if !strings.HasSuffix(processed.displayKey, ".jxl.jpeg") {
		t.Fatalf("the display copy shares a name space it cannot share: %q", processed.displayKey)
	}
}

// The row has to point `originalUrl` at the derived JPEG while `storageKey`
// stays the uploaded original, because that is the key both reprocessing and
// "Download original" read back.
func TestJPEGXLPhotoRowKeepsTheOriginalKey(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not available")
	}
	exiftool, err := exec.LookPath("exiftool")
	if err != nil {
		t.Skip("exiftool is not available")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "wall.jxl")
	makeJPEGXL(t, ffmpeg, source)
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}

	app := newTestApp(t)
	app.cfg.FFmpeg = ffmpeg
	app.cfg.ExifTool = exiftool
	const key = "photos/wall.jxl"
	if _, err := app.storage.Create(context.Background(), key, raw, "image/jxl"); err != nil {
		t.Fatal(err)
	}

	task := &Task{ID: 1, Payload: map[string]any{"type": "photo", "storageKey": key}}
	if err := app.processPhoto(context.Background(), task); err != nil {
		t.Fatalf("processPhoto: %v", err)
	}

	var storageKey, originalURL string
	if err := app.db.QueryRow(`SELECT storage_key,original_url FROM photos WHERE id=?`, safePhotoID(key)).Scan(&storageKey, &originalURL); err != nil {
		t.Fatal(err)
	}
	if storageKey != key {
		t.Fatalf("storage_key = %q, want the uploaded original %q", storageKey, key)
	}
	if !strings.HasSuffix(originalURL, key+".jpeg") {
		t.Fatalf("original_url = %q, want the derived JPEG beside %q", originalURL, key)
	}
	if _, err := app.storage.Get(context.Background(), key+".jpeg"); err != nil {
		t.Fatalf("the derived JPEG named by the row is missing: %v", err)
	}
}

// A JPEG XL original is the file both "Download original" and a later location
// erase work on, so it is served only while it is the exact stored original of
// a current photo, and then under that photo's album rules. A key a replaced
// photo left behind no longer names anything the gallery owns, and because the
// bytes can change, an answer is never published as an immutable cache entry.
func TestTheJPEGXLOriginalIsServedOnlyThroughItsCurrentPhoto(t *testing.T) {
	app := newTestApp(t)
	const key = "photos/wall.jxl"
	if _, err := app.storage.Create(context.Background(), key, []byte("jxl bytes"), "image/jxl"); err != nil {
		t.Fatal(err)
	}
	insertAccessPhoto(t, app, "wall", map[string]string{"storage_key": key})

	get := func(target string, admin bool) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		request := anonymous(http.MethodGet, target, nil)
		if admin {
			request = adminRequest(t, app, http.MethodGet, target, nil)
		}
		app.ServeHTTP(response, request)
		return response
	}

	public := get("/image/"+key, false)
	if public.Code != http.StatusOK {
		t.Fatalf("public original status = %d, want 200", public.Code)
	}
	if cache := public.Header().Get("Cache-Control"); cache != mediaCacheControl(true, true) {
		t.Fatalf("public original cache-control = %q, want %q", cache, mediaCacheControl(true, true))
	}
	if admin := get("/image/"+key, true); admin.Code != http.StatusOK {
		t.Fatalf("admin original status = %d, want 200", admin.Code)
	}

	// An object can outlive the row that named it. Knowing its address must not
	// be enough to download a version the gallery no longer publishes.
	if _, err := app.storage.Create(context.Background(), "photos/old.jxl", []byte("old bytes"), "image/jxl"); err != nil {
		t.Fatal(err)
	}
	if stale := get("/image/photos/old.jxl", false); stale.Code != http.StatusNotFound {
		t.Fatalf("stale original status = %d, want 404", stale.Code)
	}
	if admin := get("/image/photos/old.jxl", true); admin.Code != http.StatusOK {
		t.Fatalf("admin stale original status = %d, want 200", admin.Code)
	}

	// The same key follows the album rules: a hidden album takes it out of
	// reach even though the object is still on disk.
	result, err := app.db.Exec(`INSERT INTO albums(title,is_hidden) VALUES('Hidden',1)`)
	if err != nil {
		t.Fatal(err)
	}
	albumID, err := result.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.db.Exec(`INSERT INTO album_photos(album_id,photo_id,position) VALUES(?,?,?)`, albumID, "wall", 1); err != nil {
		t.Fatal(err)
	}
	if hidden := get("/image/"+key, false); hidden.Code != http.StatusNotFound {
		t.Fatalf("hidden original status = %d, want 404", hidden.Code)
	}
}
