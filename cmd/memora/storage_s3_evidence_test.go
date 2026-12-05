package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type closeTrackingBody struct {
	reader     *strings.Reader
	closeCount int
}

func (b *closeTrackingBody) Read(p []byte) (int, error) { return b.reader.Read(p) }
func (b *closeTrackingBody) Close() error {
	b.closeCount++
	return nil
}

// The evidence transport reads a prefix of a 404 body before minio-go does.
// The response body it hands back must still deliver every byte and must close
// the original network body, otherwise each probe leaves a provider
// connection behind. Both a short body and one larger than the evidence
// buffer are covered; the latter is truncated by the peek but still readable.
func TestTheS3EvidenceTransportClosesTheOriginalBody(t *testing.T) {
	cases := []struct {
		name    string
		padding int
	}{
		{"short error body", 32},
		{"error body beyond the evidence buffer", 3 * 64 << 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			content := "<Error><Code>NoSuchKey</Code><Message>" + strings.Repeat("x", tc.padding) + "</Message></Error>"
			original := &closeTrackingBody{reader: strings.NewReader(content)}
			evidence := &s3Evidence{}
			req := httptest.NewRequest(http.MethodGet, "http://s3.example.test/gallery/photo.jpg", nil)
			req = req.WithContext(context.WithValue(req.Context(), s3EvidenceKey{}, evidence))
			transport := &s3EvidenceTransport{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusNotFound, Body: original, Header: http.Header{}}, nil
			})}

			response, err := transport.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if string(body) != content {
				t.Fatalf("body = %d bytes, want %d", len(body), len(content))
			}
			if !evidence.namedNotFound() {
				t.Fatal("structured error was not recorded")
			}
			if err := response.Body.Close(); err != nil {
				t.Fatalf("close body: %v", err)
			}
			if original.closeCount != 1 {
				t.Fatalf("original body closed %d times, want 1", original.closeCount)
			}
		})
	}
}
