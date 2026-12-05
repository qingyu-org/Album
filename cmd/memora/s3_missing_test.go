package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/minio/minio-go/v7"
)

// The S3 SDK and the /image/ handler must agree on what a missing object is.
// minio-go turns any 404 for an object into NoSuchKey when the response body
// does not decode, so a plain HTML 404 must stay non-destructive. Only an
// error the provider itself named may clear photo and album references.
func s3StorageAnswering(t *testing.T, headCode, errorBody string) *S3Storage {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			if headCode != "" {
				w.Header().Set("X-Minio-Error-Code", headCode)
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if errorBody == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, errorBody)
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

const s3PhotoKey = "photos/s3-photo.jpg"

const s3StructuredNoSuchKey = `<Error><Code>NoSuchKey</Code><Message>The specified key does not exist.</Message></Error>`

func s3PhotoApp(t *testing.T, headCode, errorBody string) *App {
	t.Helper()
	app := newTestApp(t)
	app.storage = s3StorageAnswering(t, headCode, errorBody)
	insertAccessPhoto(t, app, "s3-photo", map[string]string{
		"storage_key":   s3PhotoKey,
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

// A bare HTML 404 is exactly what a misrouted base URL returns. minio-go
// synthesizes NoSuchKey for it because HEAD carries no error body, so the
// storage layer has to ask again with GET before deleting anything.
func TestAnS3BareHTML404KeepsPhotoAndAlbumReferences(t *testing.T) {
	app := s3PhotoApp(t, "", "")
	storage := app.storage.(*S3Storage)
	// The SDK alone synthesizes NoSuchKey from this unnamed 404; that is the
	// trap the storage layer has to see through.
	if _, err := storage.client.StatObject(context.Background(), "gallery", s3PhotoKey, minio.StatObjectOptions{}); !s3ObjectMissingCode(err) {
		t.Fatalf("SDK stat error = %v, want a synthesized NoSuchKey", err)
	}
	if _, _, err := storage.Open(context.Background(), s3PhotoKey); err == nil || errors.Is(err, ErrStorageNotFound) {
		t.Fatalf("Open error = %v, want a non-missing provider error", err)
	}
	response := httptest.NewRecorder()
	app.ServeHTTP(response, anonymous(http.MethodGet, "/image/"+s3PhotoKey, nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.Code)
	}
	if _, err := app.storage.Meta(context.Background(), s3PhotoKey); err == nil || errors.Is(err, ErrStorageNotFound) {
		t.Fatalf("bare 404 Meta error = %v, want a non-missing provider error", err)
	}
	assertS3PhotoReferences(t, app, 1, 1)
}

func TestAnS3BucketErrorKeepsPhotoAndAlbumReferences(t *testing.T) {
	app := s3PhotoApp(t, "NoSuchBucket", "")
	response := httptest.NewRecorder()
	app.ServeHTTP(response, anonymous(http.MethodGet, "/image/"+s3PhotoKey, nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.Code)
	}
	if _, err := app.storage.Meta(context.Background(), s3PhotoKey); err == nil || errors.Is(err, ErrStorageNotFound) {
		t.Fatalf("NoSuchBucket Meta error = %v, want a non-missing provider error", err)
	}
	assertS3PhotoReferences(t, app, 1, 1)
}

// An SDK-synthesized NotFound also describes an unnamed 404, so it may not
// clear photo or album data either.
func TestAnS3SynthesizedNotFoundKeepsPhotoAndAlbumReferences(t *testing.T) {
	app := s3PhotoApp(t, "NotFound", "")
	response := httptest.NewRecorder()
	app.ServeHTTP(response, anonymous(http.MethodGet, "/image/"+s3PhotoKey, nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.Code)
	}
	assertS3PhotoReferences(t, app, 1, 1)
}

// A structured NoSuchKey names the object in the provider's answer, so the
// stale reference is cleaned as before.
func TestAnS3StructuredNoSuchKeyStillClearsTheStalePhoto(t *testing.T) {
	app := s3PhotoApp(t, "", s3StructuredNoSuchKey)
	response := httptest.NewRecorder()
	app.ServeHTTP(response, anonymous(http.MethodGet, "/image/"+s3PhotoKey, nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.Code)
	}
	assertS3PhotoReferences(t, app, 0, 0)
}

// The queue reads the same sentinel: a bucket failure is retryable, while an
// object that the provider confirms is gone is not.
func TestAnS3BucketErrorIsRetriedByTheQueue(t *testing.T) {
	app := newTestApp(t)
	app.storage = s3StorageAnswering(t, "NoSuchBucket", "")
	err := app.processTask(&Task{ID: 1, Payload: map[string]any{"type": "photo", "storageKey": s3PhotoKey}})
	if err == nil {
		t.Fatal("processTask succeeded on a bucket error")
	}
	if errors.Is(err, ErrStorageNotFound) {
		t.Fatalf("bucket error %v was classified as a permanent object miss", err)
	}
}

func TestAnS3MissingObjectIsPermanentForTheQueue(t *testing.T) {
	app := newTestApp(t)
	app.storage = s3StorageAnswering(t, "NoSuchKey", "")
	err := app.processTask(&Task{ID: 1, Payload: map[string]any{"type": "photo", "storageKey": s3PhotoKey}})
	if !errors.Is(err, ErrStorageNotFound) {
		t.Fatalf("NoSuchKey error = %v, want ErrStorageNotFound", err)
	}
}
