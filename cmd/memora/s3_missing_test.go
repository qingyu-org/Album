package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The S3 SDK and the /image/ handler must agree on what a missing object is.
// A bucket-level 404 is a provider configuration problem, not evidence that the
// photo was deleted, and deleting its row would also cascade into album
// membership. Only an object-level NoSuchKey may clear the reference.
func s3StorageAnswering(t *testing.T, code string) *S3Storage {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Minio-Error-Code", code)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	storage, err := NewS3Storage(Config{
		S3Endpoint:  server.URL,
		S3Bucket:    "gallery",
		S3AccessKey: "test-access",
		S3SecretKey: "dummy",
		S3Region:    "us-east-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return storage
}

func s3PhotoApp(t *testing.T, code string) *App {
	t.Helper()
	app := newTestApp(t)
	app.storage = s3StorageAnswering(t, code)
	insertAccessPhoto(t, app, "s3-photo", map[string]string{
		"storage_key":   "photos/s3-photo.jpg",
		"thumbnail_key": "photos/thumbs/s3-photo.webp",
	})
	if id := anAlbum(t, app, `{"title":"Trip","photoIds":["s3-photo"]}`); id == 0 {
		t.Fatal("album was not created")
	}
	return app
}

func assertS3PhotoReferences(t *testing.T, app *App, photos, links int) {
	t.Helper()
	var gotPhotos, gotLinks int
	if err := app.db.QueryRow(`SELECT COUNT(*) FROM photos WHERE id='s3-photo'`).Scan(&gotPhotos); err != nil {
		t.Fatal(err)
	}
	if err := app.db.QueryRow(`SELECT COUNT(*) FROM album_photos WHERE photo_id='s3-photo'`).Scan(&gotLinks); err != nil {
		t.Fatal(err)
	}
	if gotPhotos != photos || gotLinks != links {
		t.Fatalf("photo rows = %d, album links = %d; want %d, %d", gotPhotos, gotLinks, photos, links)
	}
}

func TestAnS3BucketErrorKeepsPhotoAndAlbumReferences(t *testing.T) {
	app := s3PhotoApp(t, "NoSuchBucket")
	response := httptest.NewRecorder()
	app.ServeHTTP(response, anonymous(http.MethodGet, "/image/photos/s3-photo.jpg", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.Code)
	}
	if _, err := app.storage.Meta(context.Background(), "photos/s3-photo.jpg"); err == nil || errors.Is(err, ErrStorageNotFound) {
		t.Fatalf("NoSuchBucket Meta error = %v, want a non-missing provider error", err)
	}
	assertS3PhotoReferences(t, app, 1, 1)
}

// The SDK may synthesize NotFound when an S3-compatible provider sends a bare
// 404. It cannot prove that the object itself is gone, so it must not clear
// photo or album data either.
func TestAnS3SynthesizedNotFoundKeepsPhotoAndAlbumReferences(t *testing.T) {
	app := s3PhotoApp(t, "NotFound")
	response := httptest.NewRecorder()
	app.ServeHTTP(response, anonymous(http.MethodGet, "/image/photos/s3-photo.jpg", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.Code)
	}
	assertS3PhotoReferences(t, app, 1, 1)
}

func TestAnS3NoSuchKeyStillClearsTheStalePhoto(t *testing.T) {
	app := s3PhotoApp(t, "NoSuchKey")
	response := httptest.NewRecorder()
	app.ServeHTTP(response, anonymous(http.MethodGet, "/image/photos/s3-photo.jpg", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.Code)
	}
	assertS3PhotoReferences(t, app, 0, 0)
}

// The queue reads the same sentinel: a bucket failure is retryable, while an
// object that the provider confirms is gone is not.
func TestAnS3BucketErrorIsRetriedByTheQueue(t *testing.T) {
	app := newTestApp(t)
	app.storage = s3StorageAnswering(t, "NoSuchBucket")
	err := app.processTask(&Task{ID: 1, Payload: map[string]any{"type": "photo", "storageKey": "photos/s3-photo.jpg"}})
	if err == nil {
		t.Fatal("processTask succeeded on a bucket error")
	}
	if errors.Is(err, ErrStorageNotFound) {
		t.Fatalf("bucket error %v was classified as a permanent object miss", err)
	}
}

func TestAnS3MissingObjectIsPermanentForTheQueue(t *testing.T) {
	app := newTestApp(t)
	app.storage = s3StorageAnswering(t, "NoSuchKey")
	err := app.processTask(&Task{ID: 1, Payload: map[string]any{"type": "photo", "storageKey": "photos/s3-photo.jpg"}})
	if !errors.Is(err, ErrStorageNotFound) {
		t.Fatalf("NoSuchKey error = %v, want ErrStorageNotFound", err)
	}
}
