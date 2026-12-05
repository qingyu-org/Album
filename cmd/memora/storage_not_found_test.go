package main

import (
	"errors"
	"io/fs"
	"testing"

	"github.com/minio/minio-go/v7"
)

// Only a provider's explicit object-level missing answer may be skipped as a
// stale reference. A missing bucket, a bare 404, a synthesized NotFound and
// permission or corrupt-read errors have to keep failing so a real problem is
// not mistaken for an absent object.
func TestStorageNotFoundOnlyAcceptsDefiniteMissingObjects(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"local missing file", fs.ErrNotExist, true},
		{"s3 no such key", minio.ErrorResponse{Code: "NoSuchKey", StatusCode: 404}, true},
		{"s3 no such object", minio.ErrorResponse{Code: "NoSuchObject", StatusCode: 404}, true},
		{"s3 no such bucket", minio.ErrorResponse{Code: "NoSuchBucket", StatusCode: 404}, false},
		{"s3 bare 404", minio.ErrorResponse{StatusCode: 404}, false},
		{"s3 synthesized not found", minio.ErrorResponse{Code: "NotFound", StatusCode: 404}, false},
		{"s3 access denied", minio.ErrorResponse{Code: "AccessDenied", StatusCode: 403}, false},
		{"permission denied", errors.New("permission denied"), false},
		{"corrupt read", errors.New("unexpected EOF"), false},
		{"no error", nil, false},
	}
	for _, tc := range cases {
		got := errors.Is(storageNotFound(tc.err), ErrStorageNotFound)
		if got != tc.want {
			t.Errorf("%s: classified as missing = %v, want %v", tc.name, got, tc.want)
		}
	}
}
