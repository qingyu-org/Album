package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// An original is the object the server rewrites in place when metadata is
// edited or a location erased. Its bytes can change under the same address, so
// no viewer — not even an administrator — may have it published as immutable.
// Derived media (the thumbnail and the JPEG XL display copy) never change
// under their key and keep the long cache.
func TestRewritableOriginalsAreNeverPublishedAsImmutable(t *testing.T) {
	app := newTestApp(t)
	ctx := context.Background()
	objects := map[string]string{
		"photos/plain.jpg":         "plain original",
		"photos/thumbs/plain.webp": "plain thumbnail",
		"photos/wall.jxl":          "jxl original",
		"photos/wall.jxl.jpeg":     "jxl display copy",
	}
	for key, body := range objects {
		if _, err := app.storage.Create(ctx, key, []byte(body), "application/octet-stream"); err != nil {
			t.Fatal(err)
		}
	}
	insertAccessPhoto(t, app, "plain", map[string]string{
		"storage_key":   "photos/plain.jpg",
		"thumbnail_key": "photos/thumbs/plain.webp",
		"thumbnail_url": "/storage/photos/thumbs/plain.webp",
	})
	insertAccessPhoto(t, app, "wall", map[string]string{
		"storage_key":  "photos/wall.jxl",
		"original_url": "/storage/photos/wall.jxl.jpeg",
	})

	const immutable = "public, max-age=31536000, immutable"
	const private = "private, no-store"
	cases := []struct{ path, cache, body string }{
		{"/image/photos/plain.jpg", private, "plain original"},
		{"/storage/photos/plain.jpg", private, "plain original"},
		{"/thumb/photos/plain.jpg", private, ""},
		{"/image/photos/wall.jxl", private, "jxl original"},
		{"/storage/photos/wall.jxl", private, "jxl original"},
		{"/thumb/photos/wall.jxl", private, ""},
		{"/image/photos/thumbs/plain.webp", immutable, "plain thumbnail"},
		{"/storage/photos/thumbs/plain.webp", immutable, "plain thumbnail"},
		{"/thumb/photos/thumbs/plain.webp", immutable, ""},
		// The viewer copy of a JPEG XL photo is rewritten by a location
		// erase, so it is not immutable either.
		{"/image/photos/wall.jxl.jpeg", private, "jxl display copy"},
		{"/storage/photos/wall.jxl.jpeg", private, "jxl display copy"},
		{"/thumb/photos/wall.jxl.jpeg", private, ""},
	}
	for _, tc := range cases {
		for _, admin := range []bool{false, true} {
			request := anonymous(http.MethodGet, tc.path, nil)
			if admin {
				request = adminRequest(t, app, http.MethodGet, tc.path, nil)
			}
			response := httptest.NewRecorder()
			app.ServeHTTP(response, request)
			who := "anonymous"
			if admin {
				who = "admin"
			}
			if response.Code != http.StatusOK {
				t.Fatalf("%s %s status = %d, want 200", who, tc.path, response.Code)
			}
			if got := response.Header().Get("Cache-Control"); got != tc.cache {
				t.Fatalf("%s %s cache-control = %q, want %q", who, tc.path, got, tc.cache)
			}
			if tc.body != "" {
				if got := response.Body.String(); got != tc.body {
					t.Fatalf("%s %s body = %q, want %q", who, tc.path, got, tc.body)
				}
			}
		}
	}
}

// A photo held back for a password stays out of shared caches for every
// viewer, including the administrator who is allowed to read it.
func TestMediaOfALockedAlbumIsPrivateForEveryViewer(t *testing.T) {
	app := newTestApp(t)
	albumID := aLockedAlbum(t, app, "hunter2")
	const private = "private, no-store"

	for _, path := range []string{"/image/photos/secret.jpg", "/storage/photos/secret.jpg"} {
		anonymousResponse := httptest.NewRecorder()
		app.ServeHTTP(anonymousResponse, anonymous(http.MethodGet, path, nil))
		if anonymousResponse.Code != http.StatusNotFound {
			t.Fatalf("anonymous %s status = %d, want 404", path, anonymousResponse.Code)
		}

		adminResponse := httptest.NewRecorder()
		app.ServeHTTP(adminResponse, adminRequest(t, app, http.MethodGet, path, nil))
		if adminResponse.Code != http.StatusOK {
			t.Fatalf("admin %s status = %d, want 200", path, adminResponse.Code)
		}
		if got := adminResponse.Header().Get("Cache-Control"); got != private {
			t.Fatalf("admin %s cache-control = %q, want %q", path, got, private)
		}
		if got := adminResponse.Body.String(); got != "original bytes" {
			t.Fatalf("admin %s body = %q", path, got)
		}
	}

	unlock := httptest.NewRecorder()
	app.ServeHTTP(unlock, anonymous(http.MethodPost, "/api/albums/"+itoa(albumID)+"/unlock", []byte(`{"password":"hunter2"}`)))
	if unlock.Code != http.StatusOK {
		t.Fatalf("unlock status = %d", unlock.Code)
	}
	cookies := unlock.Result().Cookies()
	for _, path := range []string{"/image/photos/secret.jpg", "/storage/photos/secret.jpg"} {
		request := anonymous(http.MethodGet, path, nil)
		for _, cookie := range cookies {
			request.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		app.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("unlocked %s status = %d, want 200", path, response.Code)
		}
		if got := response.Header().Get("Cache-Control"); got != private {
			t.Fatalf("unlocked %s cache-control = %q, want %q", path, got, private)
		}
	}
}
