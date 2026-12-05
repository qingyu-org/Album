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

// A local provider can be configured with an absolute public base URL. The
// photo's originalUrl is then an absolute address that shares no spelling with
// the app's /image or /storage route, so the viewer copy has to be recognised
// by its deterministic key (the original key plus .jpeg), and the album rules
// have to follow that photo.
func TestAnAbsoluteBaseURLViewerCopyFollowsThePhoto(t *testing.T) {
	app := newTestApp(t)
	const base = "https://gallery.example.test/storage"
	app.storage = &LocalStorage{base: app.cfg.LocalPath, baseURL: base, prefix: app.cfg.LocalPrefix}
	ctx := context.Background()
	for _, id := range []string{"pub", "lock", "hid"} {
		key := "photos/" + id + ".jxl"
		display := key + ".jpeg"
		for object, body := range map[string]string{key: "original of " + id, display: "display of " + id} {
			if _, err := app.storage.Create(ctx, object, []byte(body), "image/jpeg"); err != nil {
				t.Fatal(err)
			}
		}
		insertAccessPhoto(t, app, id, map[string]string{
			"storage_key":  key,
			"original_url": base + "/" + display,
		})
	}
	lockedID := anAlbum(t, app, `{"title":"Locked","photoIds":["lock"],"password":"hunter2"}`)
	if lockedID == 0 {
		t.Fatal("locked album was not created")
	}
	if id := anAlbum(t, app, `{"title":"Hidden","photoIds":["hid"],"isHidden":true}`); id == 0 {
		t.Fatal("hidden album was not created")
	}

	const private = "private, no-store"
	get := func(path string, request *http.Request) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		app.ServeHTTP(response, request)
		return response
	}
	check := func(who, path string, request *http.Request, code int, body string) {
		t.Helper()
		response := get(path, request)
		if response.Code != code {
			t.Fatalf("%s %s status = %d, want %d", who, path, response.Code, code)
		}
		if code != http.StatusOK {
			return
		}
		if cache := response.Header().Get("Cache-Control"); cache != private {
			t.Fatalf("%s %s cache-control = %q, want %q", who, path, cache, private)
		}
		if got := response.Body.String(); got != body {
			t.Fatalf("%s %s body = %q, want %q", who, path, got, body)
		}
	}

	for _, path := range []string{
		"/image/photos/pub.jxl.jpeg",
		"/storage/photos/pub.jxl.jpeg",
	} {
		check("anonymous", path, anonymous(http.MethodGet, path, nil), http.StatusOK, "display of pub")
		check("admin", path, adminRequest(t, app, http.MethodGet, path, nil), http.StatusOK, "display of pub")
	}
	check("anonymous", "/image/photos/pub.jxl", anonymous(http.MethodGet, "/image/photos/pub.jxl", nil), http.StatusOK, "original of pub")
	for _, path := range []string{
		"/image/photos/lock.jxl.jpeg",
		"/storage/photos/lock.jxl.jpeg",
	} {
		check("anonymous", path, anonymous(http.MethodGet, path, nil), http.StatusNotFound, "")
		check("admin", path, adminRequest(t, app, http.MethodGet, path, nil), http.StatusOK, "display of lock")
	}
	check("admin", "/image/photos/lock.jxl", adminRequest(t, app, http.MethodGet, "/image/photos/lock.jxl", nil), http.StatusOK, "original of lock")
	for _, path := range []string{
		"/image/photos/hid.jxl.jpeg",
		"/storage/photos/hid.jxl.jpeg",
	} {
		check("anonymous", path, anonymous(http.MethodGet, path, nil), http.StatusNotFound, "")
		check("admin", path, adminRequest(t, app, http.MethodGet, path, nil), http.StatusOK, "display of hid")
	}

	unlock := httptest.NewRecorder()
	app.ServeHTTP(unlock, anonymous(http.MethodPost, "/api/albums/"+itoa(lockedID)+"/unlock", []byte(`{"password":"hunter2"}`)))
	if unlock.Code != http.StatusOK {
		t.Fatalf("unlock status = %d", unlock.Code)
	}
	for _, path := range []string{
		"/image/photos/lock.jxl.jpeg",
		"/storage/photos/lock.jxl.jpeg",
	} {
		request := anonymous(http.MethodGet, path, nil)
		for _, cookie := range unlock.Result().Cookies() {
			request.AddCookie(cookie)
		}
		check("unlocked", path, request, http.StatusOK, "display of lock")
	}
}
