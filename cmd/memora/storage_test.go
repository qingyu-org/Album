package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenListCreateReaderUsesRawFilePath(t *testing.T) {
	var filePath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/api/fs/put" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		filePath = r.Header.Get("File-Path")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	storage := &OpenListStorage{baseURL: server.URL, root: "photos", token: "token"}
	if _, err := storage.CreateReader(context.Background(), "folder/photo.jpg", strings.NewReader("data"), 4, "image/jpeg"); err != nil {
		t.Fatalf("CreateReader() error = %v", err)
	}
	if filePath != "/photos/folder/photo.jpg" {
		t.Fatalf("File-Path = %q, want raw Unix path", filePath)
	}
}

func TestOpenListCreateReaderRejectsBusinessError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":500,"message":"failed get storage"}`)
	}))
	defer server.Close()

	storage := &OpenListStorage{baseURL: server.URL, root: "photos", token: "token"}
	if _, err := storage.CreateReader(context.Background(), "photo.jpg", strings.NewReader("data"), 4, "image/jpeg"); err == nil || !strings.Contains(err.Error(), "provider code 500") {
		t.Fatalf("CreateReader() error = %v, want provider business error", err)
	}
}

func TestOpenListPathEscapesSegments(t *testing.T) {
	if got := openListPath("/photos/folder/a%2Fb c.jpg"); got != "/photos/folder/a%252Fb%20c.jpg" {
		t.Fatalf("openListPath() = %q", got)
	}
}

func TestOpenListOpenFallsBackToRawURL(t *testing.T) {
	const token = "token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/d/"):
			http.Error(w, "driver failed", http.StatusInternalServerError)
		case r.Method == http.MethodPost && r.URL.Path == "/api/fs/get":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{\"data\":{\"raw_url\":\"/raw/photo.jpg\"}}")
		case r.Method == http.MethodGet && r.URL.Path == "/raw/photo.jpg":
			if r.Header.Get("Authorization") != token {
				http.Error(w, "missing authorization", http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, "image-data")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	storage := &OpenListStorage{baseURL: server.URL, root: "photos", token: token, pathField: "path"}
	reader, object, err := storage.Open(context.Background(), "photo.jpg")
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if string(data) != "image-data" || object.Key != "photos/photo.jpg" {
		t.Fatalf("fallback result = %q, key %q", data, object.Key)
	}
}

func TestOpenListMissingObjectSkipsRawURLFallback(t *testing.T) {
	var getCalls, metaCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/d/"):
			getCalls++
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `<error><code>FileNotFound</code><message>file is notfound or is delete!</message></error>`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/fs/get":
			metaCalls++
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	storage := &OpenListStorage{baseURL: server.URL, root: "photos", token: "token"}
	_, _, err := storage.Open(context.Background(), "missing.jpg")
	if !errors.Is(err, ErrStorageNotFound) {
		t.Fatalf("Open() error = %v, want ErrStorageNotFound", err)
	}
	if getCalls != 1 || metaCalls != 0 {
		t.Fatalf("missing object requests = GET %d, meta %d; want GET 1, meta 0", getCalls, metaCalls)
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
	_, _, err := storage.Open(context.Background(), "photo.jpg")
	if err == nil || errors.Is(err, ErrStorageNotFound) {
		t.Fatalf("Open() error = %v, want a non-missing provider error", err)
	}
}

// OpenList can report a missing object as provider code 500 in a successful
// HTTP response. Only that exact answer, or code 404, proves the object is
// gone; a rejection that merely quotes the phrase, another code, or a failed
// HTTP response must stay a provider error, because callers delete photo rows
// on ErrStorageNotFound.
func TestOpenListMetaClassifiesOnlyExplicitMissingObjects(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		missing bool
	}{
		{"provider 500 object not found", http.StatusOK, `{"code":500,"message":"object not found"}`, true},
		{"provider 500 object not found padded", http.StatusOK, `{"code":500,"message":" Object Not Found "}`, true},
		{"provider 404", http.StatusOK, `{"code":404}`, true},
		{"storage unavailable", http.StatusOK, `{"code":500,"message":"failed get storage: storage not found"}`, false},
		{"permission error quoting the phrase", http.StatusOK, `{"code":500,"message":"permission denied: rawPath: /object not found"}`, false},
		{"forbidden object not found", http.StatusOK, `{"code":403,"message":"object not found"}`, false},
		{"missing error over HTTP 500", http.StatusInternalServerError, `{"code":500,"message":"object not found"}`, false},
		{"bare HTTP 404 route", http.StatusNotFound, `404 page not found`, false},
		{"HTTP 404 provider envelope", http.StatusNotFound, `{"code":404,"message":"object not found"}`, true},
		{"HTTP 404 forbidden envelope", http.StatusNotFound, `{"code":403,"message":"object not found"}`, false},
		{"HTTP 404 file not found document", http.StatusNotFound, `<error><code>FileNotFound</code><message>file is notfound or is delete!</message></error>`, true},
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

func TestOpenListCustomDownloadEscapesQuery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("file"); got != "/photos/folder/a b.jpg" {
			t.Errorf("file query = %q", got)
		}
		_, _ = io.WriteString(w, "image-data")
	}))
	defer server.Close()

	storage := &OpenListStorage{baseURL: server.URL, root: "photos", download: "/download", pathField: "file"}
	reader, _, err := storage.Open(context.Background(), "folder/a b.jpg")
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer reader.Close()
}

func TestParseTimeOpenListFormat(t *testing.T) {
	got := parseTime("Aug 27, 2026, 12:40:55\u202fAM +08")
	_, offset := got.Zone()
	if got.IsZero() || got.Hour() != 0 || got.Minute() != 40 || offset != 8*60*60 {
		t.Fatalf("parseTime() = %v", got)
	}
}
