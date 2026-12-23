package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenListCreateReaderSendsProtocolHeaders(t *testing.T) {
	var filePath, contentType, overwrite, auth, length, body string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/api/fs/put" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		filePath = r.Header.Get("File-Path")
		contentType = r.Header.Get("Content-Type")
		overwrite = r.Header.Get("Overwrite")
		auth = r.Header.Get("Authorization")
		length = r.Header.Get("Content-Length")
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":200}`)
	}))
	defer server.Close()

	storage := &OpenListStorage{baseURL: server.URL, root: "photos", token: "token"}
	object, err := storage.CreateReader(context.Background(), "folder/photo.jpg", strings.NewReader("data"), 4, "image/jpeg")
	if err != nil {
		t.Fatalf("CreateReader() error = %v", err)
	}
	if object.Key != "photos/folder/photo.jpg" || object.Size != 4 {
		t.Fatalf("CreateReader() object = %+v", object)
	}
	if filePath != "/photos/folder/photo.jpg" {
		t.Fatalf("File-Path = %q, want raw Unix path", filePath)
	}
	if contentType != "image/jpeg" || overwrite != "true" || auth != "token" || length != "4" || body != "data" {
		t.Fatalf("upload headers/body = content-type %q overwrite %q auth %q length %q body %q", contentType, overwrite, auth, length, body)
	}
}

func TestOpenListCreateReaderReportsProviderFailures(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"business error", http.StatusOK, `{"code":500,"message":"quota exceeded"}`, "(code 500): quota exceeded"},
		{"storage error", http.StatusOK, `{"code":500,"message":"failed get storage"}`, "failed get storage"},
		{"proxy HTML status", http.StatusTeapot, "<html>\n  <body>Request rejected by WAF</body>\n</html>", "(HTTP 418): <html> <body>Request rejected by WAF"},
		{"envelope missing", http.StatusOK, `<html>Sign in</html>`, "unexpected response: <html>Sign in</html>"},
		{"empty body", http.StatusOK, ``, "unexpected response"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()

			storage := &OpenListStorage{baseURL: server.URL, root: "photos", token: "token"}
			_, err := storage.CreateReader(context.Background(), "photo.jpg", strings.NewReader("data"), 4, "image/jpeg")
			if err == nil || errors.Is(err, ErrStorageNotFound) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("CreateReader() error = %v, want non-missing error containing %q", err, tc.want)
			}
		})
	}
}

func TestOpenListOpenUsesMetadataRawURLWithoutToken(t *testing.T) {
	const token = "token"
	var rawAuthorization string
	var rawCalls, downloadRouteCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/fs/get":
			if r.Header.Get("Authorization") != token {
				http.Error(w, "missing authorization", http.StatusUnauthorized)
				return
			}
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			if payload["path"] != "/photos/photo.jpg" {
				t.Fatalf("metadata path = %#v", payload["path"])
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"code":200,"data":{"size":10,"modified":"2026-01-02T00:00:00Z","raw_url":"/raw/photo.jpg"}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/raw/photo.jpg":
			rawCalls++
			rawAuthorization = r.Header.Get("Authorization")
			if rawAuthorization != "" {
				http.Error(w, "credential must not travel to raw_url", http.StatusForbidden)
				return
			}
			_, _ = io.WriteString(w, "image-data")
		case strings.HasPrefix(r.URL.Path, "/d/"):
			downloadRouteCalls++
			http.Error(w, "unexpected direct download route", http.StatusBadRequest)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	storage := &OpenListStorage{baseURL: server.URL, root: "photos", token: token}
	reader, object, err := storage.Open(context.Background(), "photo.jpg")
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if string(data) != "image-data" || object.Key != "photos/photo.jpg" || object.Size != 10 {
		t.Fatalf("Open() result = %q, object %+v", data, object)
	}
	if object.ModTime.Year() != 2026 {
		t.Fatalf("Open() modtime = %v", object.ModTime)
	}
	if rawCalls != 1 || downloadRouteCalls != 0 || rawAuthorization != "" {
		t.Fatalf("download requests = raw %d, /d %d, raw authorization %q", rawCalls, downloadRouteCalls, rawAuthorization)
	}
}

func TestOpenListOpenClassifiesDownloadFailures(t *testing.T) {
	cases := []struct {
		name      string
		meta      string
		rawStatus int
		rawBody   string
		missing   bool
		want      string
	}{
		{name: "metadata missing", meta: `{"code":404}`, missing: true},
		{name: "metadata directory", meta: `{"code":200,"data":{"is_dir":true,"raw_url":""}}`, missing: true},
		{name: "raw link missing", meta: `{"code":200,"data":{"raw_url":""}}`, want: "missing raw_url in metadata"},
		{name: "raw link invalid", meta: `{"code":200,"data":{"raw_url":"://bad"}}`, want: "invalid download URL"},
		{name: "raw link unsafe protocol", meta: `{"code":200,"data":{"raw_url":"data:text/plain,evil"}}`, want: "invalid download URL protocol"},
		{name: "raw link 404", meta: `{"code":200,"data":{"raw_url":"/raw/photo.jpg"}}`, rawStatus: http.StatusNotFound, missing: true},
		{name: "raw link 503", meta: `{"code":200,"data":{"raw_url":"/raw/photo.jpg"}}`, rawStatus: http.StatusServiceUnavailable, rawBody: "upstream unavailable", want: "(HTTP 503): upstream unavailable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var rawCalls int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/fs/get" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, tc.meta)
					return
				}
				rawCalls++
				status := tc.rawStatus
				if status == 0 {
					status = http.StatusOK
				}
				w.WriteHeader(status)
				_, _ = io.WriteString(w, tc.rawBody)
			}))
			defer server.Close()

			storage := &OpenListStorage{baseURL: server.URL, root: "photos", token: "token"}
			reader, _, err := storage.Open(context.Background(), "photo.jpg")
			if reader != nil {
				reader.Close()
			}
			if tc.missing {
				if !errors.Is(err, ErrStorageNotFound) {
					t.Fatalf("Open() error = %v, want ErrStorageNotFound", err)
				}
				wantRawCalls := 0
				if tc.rawStatus != 0 {
					wantRawCalls = 1
				}
				if rawCalls != wantRawCalls {
					t.Fatalf("raw link requested %d times, want %d", rawCalls, wantRawCalls)
				}
				return
			}
			if err == nil || errors.Is(err, ErrStorageNotFound) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Open() error = %v, want non-missing error containing %q", err, tc.want)
			}
		})
	}
}

// A 404 from a base URL that routes to something else is not an object-level
// answer. Treating it as missing would let a misconfigured base URL clear
// photo rows on every request.
func TestOpenListRoute404IsNotObjectMissing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer server.Close()

	storage := &OpenListStorage{baseURL: server.URL, root: "photos", token: "token"}
	if _, err := storage.Meta(context.Background(), "photo.jpg"); err == nil || errors.Is(err, ErrStorageNotFound) {
		t.Fatalf("Meta() error = %v, want a non-missing provider error", err)
	}
	if _, _, err := storage.Open(context.Background(), "photo.jpg"); err == nil || errors.Is(err, ErrStorageNotFound) {
		t.Fatalf("Open() error = %v, want a non-missing provider error", err)
	}
}

func TestOpenListPathEscapesSegments(t *testing.T) {
	if got := openListPath("/photos/folder/a%2Fb c.jpg"); got != "/photos/folder/a%252Fb%20c.jpg" {
		t.Fatalf("openListPath() = %q", got)
	}
}

func TestOpenListPublicURLEncodesSegments(t *testing.T) {
	storage := &OpenListStorage{baseURL: "https://openlist.example/", root: "photos"}
	const key = "folder/my photo 旅行.jpg"
	const path = "/photos/folder/my%20photo%20%E6%97%85%E8%A1%8C.jpg"
	if got := storage.PublicURL(key); got != "https://openlist.example/d"+path {
		t.Fatalf("PublicURL() = %q", got)
	}
	storage.cdn = "https://cdn.example/assets/"
	if got := storage.PublicURL(key); got != "https://cdn.example/assets"+path {
		t.Fatalf("PublicURL() with CDN = %q", got)
	}
	empty := &OpenListStorage{root: "photos"}
	if got := empty.PublicURL(key); got != "" {
		t.Fatalf("PublicURL() without base or CDN = %q", got)
	}
}

// OpenList can report a missing object as provider code 500 in a successful
// HTTP response. Only an explicit missing-object reason, or code 404, proves
// the object is gone; storage-level failures and permission errors whose path
// happens to quote the wording must stay provider errors, because callers
// delete photo rows on ErrStorageNotFound.
func TestOpenListMetaClassifiesOnlyExplicitMissingObjects(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		missing bool
	}{
		{"provider 500 object not found", http.StatusOK, `{"code":500,"message":"object not found"}`, true},
		{"provider 500 object not found padded", http.StatusOK, `{"code":500,"message":" Object Not Found "}`, true},
		{"provider 500 file does not exist", http.StatusOK, `{"code":500,"message":"file does not exist"}`, true},
		{"provider 500 no such file", http.StatusOK, `{"code":500,"message":"open /photos/missing.mov: no such file or directory"}`, true},
		{"provider 500 missing path in permission-shaped prefix", http.StatusOK, `{"code":500,"message":"failed to get obj: stat /data/file not found/a.jpg: no such file or directory"}`, true},
		{"provider 500 rawPath echo hidden", http.StatusOK, `{"code":500,"message":"object not found; rawPath: /photos/storage not found.MOV"}`, true},
		{"provider 404", http.StatusOK, `{"code":404}`, true},
		{"storage unavailable", http.StatusOK, `{"code":500,"message":"failed get storage: storage not found"}`, false},
		{"storage unavailable with rawPath", http.StatusOK, `{"code":500,"message":"failed get storage: storage not found; rawPath: /photos/file not found.MOV"}`, false},
		{"permission error quoting the phrase", http.StatusOK, `{"code":500,"message":"permission denied: rawPath: /object not found"}`, false},
		{"permission error with file not found directory", http.StatusOK, `{"code":500,"message":"failed to get obj: stat /data/file not found/a.jpg: permission denied"}`, false},
		{"missing bucket", http.StatusOK, `{"code":500,"message":"The specified bucket does not exist"}`, false},
		{"storage does not exist", http.StatusOK, `{"code":500,"message":"storage does not exist"}`, false},
		{"mount does not exist", http.StatusOK, `{"code":500,"message":"mount does not exist"}`, false},
		{"record not found", http.StatusOK, `{"code":500,"message":"record not found"}`, false},
		{"upstream unavailable", http.StatusOK, `{"code":500,"message":"upstream unavailable"}`, false},
		{"empty message", http.StatusOK, `{"code":500}`, false},
		{"forbidden object not found", http.StatusOK, `{"code":403,"message":"object not found"}`, false},
		{"missing error over HTTP 500", http.StatusInternalServerError, `{"code":500,"message":"object not found"}`, false},
		{"bare HTTP 404 route", http.StatusNotFound, `404 page not found`, false},
		{"HTTP 404 provider envelope", http.StatusNotFound, `{"code":404,"message":"object not found"}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()

			storage := &OpenListStorage{baseURL: server.URL, root: "photos", token: "token"}
			if _, err := storage.Meta(context.Background(), "photo.jpg"); tc.missing {
				if !errors.Is(err, ErrStorageNotFound) {
					t.Fatalf("Meta() error = %v, want ErrStorageNotFound", err)
				}
			} else if err == nil || errors.Is(err, ErrStorageNotFound) {
				t.Fatalf("Meta() error = %v, want a non-missing provider error", err)
			}
		})
	}
}

func TestOpenListMetaRejectsMalformedPayloads(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"missing data", `{"code":200}`, "missing metadata payload"},
		{"null data", `{"code":200,"data":null}`, "missing metadata payload"},
		{"array data", `{"code":200,"data":[]}`, "missing metadata payload"},
		{"HTML login page", `<html>Sign in</html>`, "unexpected response: <html>Sign in</html>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()

			storage := &OpenListStorage{baseURL: server.URL, root: "photos", token: "token"}
			_, err := storage.Meta(context.Background(), "photo.jpg")
			if err == nil || errors.Is(err, ErrStorageNotFound) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Meta() error = %v, want non-missing error containing %q", err, tc.want)
			}
		})
	}
}

func TestOpenListDeleteIsIdempotentButReportsRefusals(t *testing.T) {
	var reply string
	var received map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/fs/remove" || r.Header.Get("Authorization") != "token" {
			t.Fatalf("unexpected delete request %s %s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		_ = json.NewDecoder(r.Body).Decode(&received)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	}))
	defer server.Close()

	storage := &OpenListStorage{baseURL: server.URL, root: "photos", token: "token"}
	reply = `{"code":200}`
	if err := storage.Delete(context.Background(), "test.jpg"); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if received["dir"] != "/photos" {
		t.Fatalf("delete payload = %#v", received)
	}
	names, _ := received["names"].([]any)
	if len(names) != 1 || names[0] != "test.jpg" {
		t.Fatalf("delete payload = %#v", received)
	}
	reply = `{"code":500,"message":"object not found"}`
	if err := storage.Delete(context.Background(), "test.jpg"); err != nil {
		t.Fatalf("Delete() of absent object error = %v, want idempotent success", err)
	}
	for _, tc := range []struct{ name, body, want string }{
		{"permission denied", `{"code":403,"message":"permission denied"}`, "(code 403): permission denied"},
		{"missing bucket", `{"code":500,"message":"The specified bucket does not exist"}`, "The specified bucket does not exist"},
		{"permission path quoting missing wording", `{"code":500,"message":"failed to remove: unlink /data/file not found/a.jpg: permission denied"}`, "permission denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply = tc.body
			err := storage.Delete(context.Background(), "test.jpg")
			if err == nil || errors.Is(err, ErrStorageNotFound) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Delete() error = %v, want non-missing error containing %q", err, tc.want)
			}
		})
	}
}

func TestOpenListMissingObjectIsNotRetryable(t *testing.T) {
	app := newTestApp(t)
	result, err := app.db.Exec(`INSERT INTO pipeline_queue(payload,max_attempts,status) VALUES('{}',3,'in-stages')`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := result.LastInsertId()
	app.failTaskPermanent(id, ErrStorageNotFound.Error())

	var status string
	var attempts int
	if err := app.db.QueryRow(`SELECT status,attempts FROM pipeline_queue WHERE id=?`, id).Scan(&status, &attempts); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || attempts != 3 {
		t.Fatalf("permanent failure = status %q attempts %d, want failed/3", status, attempts)
	}
}

func TestParseTimeOpenListFormat(t *testing.T) {
	got := parseTime("Aug 27, 2026, 12:40:55\u202fAM +08")
	_, offset := got.Zone()
	if got.IsZero() || got.Hour() != 0 || got.Minute() != 40 || offset != 8*60*60 {
		t.Fatalf("parseTime() = %v", got)
	}
}
