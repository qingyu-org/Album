package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Object struct {
	Key     string
	Size    int64
	ModTime time.Time
}

var storageHTTPClient = &http.Client{Timeout: 2 * time.Minute}
var externalHTTPClient = &http.Client{Timeout: 30 * time.Second}

// ErrStorageNotFound identifies a provider response that definitively says
// the object no longer exists. Callers can clean stale database references
// without treating transient provider failures as missing media.
var ErrStorageNotFound = errors.New("storage object not found")

// storageNotFound turns a provider's definite, object-level "this object does
// not exist" answer into ErrStorageNotFound, so every caller makes the same
// decision. Only an explicit object-missing code qualifies: a bare 404, a
// synthesized NotFound, or NoSuchBucket may describe a missing bucket, a
// misrouted request or a provider fault, and callers delete photo and album
// references on this sentinel. Permission, network and corrupt-read failures
// are returned unchanged for the same reason.
func storageNotFound(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %v", ErrStorageNotFound, err)
	}
	if s3ObjectMissingCode(err) {
		return fmt.Errorf("%w: %v", ErrStorageNotFound, err)
	}
	return err
}

func s3ObjectMissingCode(err error) bool {
	var response minio.ErrorResponse
	if !errors.As(err, &response) {
		return false
	}
	switch response.Code {
	case "NoSuchKey", "NoSuchObject", "NoSuchVersion":
		return true
	}
	return false
}

func s3MissingCandidate(err error) bool {
	var response minio.ErrorResponse
	if !errors.As(err, &response) {
		return false
	}
	switch response.Code {
	case "NoSuchKey", "NoSuchObject", "NoSuchVersion", "NotFound":
		return true
	}
	return response.Code == "" && response.StatusCode == http.StatusNotFound
}

type s3EvidenceKey struct{}

// s3Evidence remembers whether a 404 response named its error in an XML body
// or a MinIO header. minio-go synthesizes NoSuchKey for any object 404 whose
// body it cannot decode, so the HTTP response is the only place where a
// genuine missing object still differs from a misrouted request. Callers use
// this before turning a 404 into the destructive ErrStorageNotFound.
type s3Evidence struct {
	mu       sync.Mutex
	notFound bool
	named    bool
}

func (e *s3Evidence) record(named bool) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.notFound = true
	e.named = named
	e.mu.Unlock()
}

func (e *s3Evidence) reset() {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.notFound = false
	e.named = false
	e.mu.Unlock()
}

func (e *s3Evidence) namedNotFound() bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.notFound && e.named
}

// s3EvidenceTransport watches error responses on their way into minio-go
// without consuming them, so the caller can tell a provider-named error from
// a synthesized one.
type s3EvidenceTransport struct{ base http.RoundTripper }

func (t *s3EvidenceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp == nil || resp.StatusCode != http.StatusNotFound {
		return resp, err
	}
	evidence, _ := req.Context().Value(s3EvidenceKey{}).(*s3Evidence)
	if evidence == nil {
		return resp, nil
	}
	named := strings.TrimSpace(resp.Header.Get("X-Minio-Error-Code")) != ""
	if resp.Body != nil && !named {
		original := resp.Body
		prefix, readErr := io.ReadAll(io.LimitReader(original, 64<<10))
		resp.Body = &s3ReplayBody{reader: io.MultiReader(bytes.NewReader(prefix), original), body: original}
		named = readErr == nil && s3ErrorBodyNamesCode(prefix)
	}
	evidence.record(named)
	return resp, nil
}

// s3ReplayBody serves the bytes the transport peeked at first, then continues
// with the original response body. Close must reach the original body so the
// provider connection is released even when the peek consumed it to EOF.
type s3ReplayBody struct {
	reader io.Reader
	body   io.ReadCloser
}

func (b *s3ReplayBody) Read(p []byte) (int, error) { return b.reader.Read(p) }
func (b *s3ReplayBody) Close() error               { return b.body.Close() }

func s3ErrorBodyNamesCode(body []byte) bool {
	decoder := xml.NewDecoder(bytes.NewReader(body))
	for {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "Code" {
			continue
		}
		var code string
		if err := decoder.DecodeElement(&code, &start); err != nil {
			return false
		}
		return strings.TrimSpace(code) != ""
	}
}

type Storage interface {
	Create(context.Context, string, []byte, string) (Object, error)
	Get(context.Context, string) ([]byte, error)
	Delete(context.Context, string) error
	Meta(context.Context, string) (Object, error)
	PublicURL(string) string
	SignedURL(context.Context, string, string) (string, error)
	Prefix() string
}

type ReaderStorage interface {
	Open(context.Context, string) (io.ReadCloser, Object, error)
}

type ReaderWriterStorage interface {
	CreateReader(context.Context, string, io.Reader, int64, string) (Object, error)
}

type LocalStorage struct{ base, baseURL, prefix string }

func (s *LocalStorage) Prefix() string { return strings.Trim(s.prefix, "/") }
func (s *LocalStorage) Open(_ context.Context, key string) (io.ReadCloser, Object, error) {
	p, err := s.path(key)
	if err != nil {
		return nil, Object{}, err
	}
	file, err := os.Open(p)
	if err != nil {
		return nil, Object{}, storageNotFound(err)
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, Object{}, err
	}
	return file, Object{Key: storageKey(s.prefix, key), Size: info.Size(), ModTime: info.ModTime()}, nil
}
func (s *LocalStorage) path(key string) (string, error) {
	rawKey := strings.TrimLeft(strings.ReplaceAll(key, "\\", "/"), "/")
	cleanedKey := filepath.Clean(filepath.FromSlash(rawKey))
	if rawKey == "" || cleanedKey == "." || cleanedKey == ".." || strings.HasPrefix(cleanedKey, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("invalid storage key")
	}
	key = strings.TrimLeft(storageKey(s.prefix, filepath.ToSlash(cleanedKey)), "/")
	return filepath.Join(s.base, filepath.FromSlash(key)), nil
}
func (s *LocalStorage) Create(ctx context.Context, key string, data []byte, contentType string) (Object, error) {
	return s.CreateReader(ctx, key, bytes.NewReader(data), int64(len(data)), contentType)
}
func (s *LocalStorage) CreateReader(_ context.Context, key string, reader io.Reader, size int64, _ string) (Object, error) {
	p, err := s.path(key)
	if err != nil {
		return Object{}, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return Object{}, err
	}
	tmp := p + fmt.Sprintf(".tmp-%d", time.Now().UnixNano())
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return Object{}, err
	}
	written, copyErr := io.Copy(file, reader)
	closeErr := file.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return Object{}, copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return Object{}, closeErr
	}
	if size >= 0 && written != size {
		_ = os.Remove(tmp)
		return Object{}, fmt.Errorf("short storage write: wrote %d of %d bytes", written, size)
	}
	if err := os.Chmod(tmp, 0644); err != nil {
		_ = os.Remove(tmp)
		return Object{}, err
	}
	if err := os.Rename(tmp, p); err != nil {
		return Object{}, err
	}
	st, err := os.Stat(p)
	if err != nil {
		return Object{}, err
	}
	return Object{Key: storageKey(s.prefix, key), Size: st.Size(), ModTime: st.ModTime()}, nil
}
func (s *LocalStorage) Get(_ context.Context, key string) ([]byte, error) {
	p, err := s.path(key)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	return data, storageNotFound(err)
}
func (s *LocalStorage) Delete(_ context.Context, key string) error {
	p, err := s.path(key)
	if err != nil {
		return err
	}
	err = os.Remove(p)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}
func (s *LocalStorage) Meta(_ context.Context, key string) (Object, error) {
	p, err := s.path(key)
	if err != nil {
		return Object{}, err
	}
	st, err := os.Stat(p)
	if err != nil {
		return Object{}, storageNotFound(err)
	}
	return Object{Key: storageKey(s.prefix, key), Size: st.Size(), ModTime: st.ModTime()}, nil
}
func (s *LocalStorage) PublicURL(key string) string {
	return strings.TrimRight(s.baseURL, "/") + "/" + storageKey(s.prefix, key)
}
func (s *LocalStorage) SignedURL(_ context.Context, key, _ string) (string, error) {
	return "/api/photos/upload?key=" + urlQueryEscape(storageKey(s.prefix, key)), nil
}
func urlQueryEscape(v string) string { return url.QueryEscape(v) }

type S3Storage struct {
	client *minio.Client
	// core speaks the multipart calls an upload of parts needs, which the
	// convenience client does not expose.
	core                *minio.Core
	bucket, prefix, cdn string
	endpoint, region    string
}

func NewS3Storage(c Config) (*S3Storage, error) {
	endpoint := strings.TrimPrefix(strings.TrimPrefix(c.S3Endpoint, "https://"), "http://")
	secure := strings.HasPrefix(c.S3Endpoint, "https://")
	clientOptions := minio.Options{Creds: credentials.NewStaticV4(c.S3AccessKey, c.S3SecretKey, c.S3Region), Secure: secure, Region: c.S3Region}
	if c.S3PathStyle {
		clientOptions.BucketLookup = minio.BucketLookupPath
	}
	baseTransport, err := minio.DefaultTransport(secure)
	if err != nil {
		return nil, err
	}
	clientOptions.Transport = &s3EvidenceTransport{base: baseTransport}
	client, err := minio.New(endpoint, &clientOptions)
	if err != nil {
		return nil, err
	}
	core, err := minio.NewCore(endpoint, &clientOptions)
	if err != nil {
		return nil, err
	}
	return &S3Storage{client: client, core: core, bucket: c.S3Bucket, prefix: strings.Trim(c.S3Prefix, "/"), cdn: strings.TrimRight(c.S3CDN, "/"), endpoint: c.S3Endpoint, region: c.S3Region}, nil
}
func (s *S3Storage) Prefix() string      { return s.prefix }
func (s *S3Storage) key(k string) string { return storageKey(s.prefix, k) }
func (s *S3Storage) Create(ctx context.Context, k string, d []byte, ct string) (Object, error) {
	return s.CreateReader(ctx, k, bytes.NewReader(d), int64(len(d)), ct)
}
func (s *S3Storage) CreateReader(ctx context.Context, k string, reader io.Reader, size int64, ct string) (Object, error) {
	k = s.key(k)
	_, err := s.client.PutObject(ctx, s.bucket, k, reader, size, minio.PutObjectOptions{ContentType: ct})
	return Object{Key: k, Size: size, ModTime: time.Now()}, err
}
func (s *S3Storage) Open(ctx context.Context, k string) (io.ReadCloser, Object, error) {
	key := s.key(k)
	evidence := &s3Evidence{}
	ctx = context.WithValue(ctx, s3EvidenceKey{}, evidence)
	reader, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, Object{}, storageNotFound(err)
	}
	meta, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err == nil {
		return reader, Object{Key: key, Size: meta.Size, ModTime: meta.LastModified}, nil
	}
	reader.Close()
	if !s3MissingCandidate(err) {
		return nil, Object{}, storageNotFound(err)
	}
	if evidence.namedNotFound() && s3ObjectMissingCode(err) {
		return nil, Object{}, fmt.Errorf("%w: %v", ErrStorageNotFound, err)
	}
	// A HEAD 404 carries no error body, so minio-go reports any 404 as
	// NoSuchKey. Ask with GET, whose body can name the object-level error,
	// before letting a caller delete the photo record.
	confirmErr := s.confirmObjectMissing(ctx, key)
	if confirmErr == nil {
		return nil, Object{}, fmt.Errorf("%w: %v", ErrStorageNotFound, err)
	}
	return nil, Object{}, fmt.Errorf("stat %s: %v; missing not confirmed: %v", key, err, confirmErr)
}

// confirmObjectMissing asks the provider again with GET. It answers nil only
// when the error body or a MinIO header explicitly names an object-level miss;
// a bare 404, a bucket error or a readable object stays a non-missing error.
func (s *S3Storage) confirmObjectMissing(ctx context.Context, key string) error {
	evidence, _ := ctx.Value(s3EvidenceKey{}).(*s3Evidence)
	evidence.reset()
	object, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return err
	}
	defer object.Close()
	var probe [1]byte
	n, readErr := object.Read(probe[:])
	if n > 0 {
		return errors.New("object is readable")
	}
	if readErr == nil || errors.Is(readErr, io.EOF) {
		return errors.New("object is present")
	}
	if evidence != nil && evidence.namedNotFound() && s3ObjectMissingCode(readErr) {
		return nil
	}
	return readErr
}
func (s *S3Storage) Get(ctx context.Context, k string) ([]byte, error) {
	o, _, err := s.Open(ctx, k)
	if err != nil {
		return nil, err
	}
	defer o.Close()
	return io.ReadAll(o)
}
func (s *S3Storage) Delete(ctx context.Context, k string) error {
	return s.client.RemoveObject(ctx, s.bucket, s.key(k), minio.RemoveObjectOptions{})
}
func (s *S3Storage) Meta(ctx context.Context, k string) (Object, error) {
	key := s.key(k)
	evidence := &s3Evidence{}
	ctx = context.WithValue(ctx, s3EvidenceKey{}, evidence)
	st, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		// Without a confirming GET only a provider-named object error may
		// clear a stored reference.
		if evidence.namedNotFound() && s3ObjectMissingCode(err) {
			return Object{}, fmt.Errorf("%w: %v", ErrStorageNotFound, err)
		}
		return Object{}, err
	}
	return Object{Key: key, Size: st.Size, ModTime: st.LastModified}, nil
}
func (s *S3Storage) PublicURL(k string) string {
	key := s.key(k)
	if s.cdn != "" {
		return s.cdn + "/" + key
	}
	endpoint := strings.TrimRight(s.endpoint, "/")
	if endpoint == "" || strings.Contains(endpoint, "amazonaws.com") {
		return fmt.Sprintf("https://%s.s3.%s.amazonaws.com/%s", s.bucket, s.region, key)
	}
	if strings.Contains(endpoint, "aliyuncs.com") {
		if !strings.Contains(endpoint, "://") {
			return ""
		}
		parts := strings.SplitN(endpoint, "://", 2)
		return parts[0] + "://" + s.bucket + "." + parts[1] + "/" + key
	}
	return endpoint + "/" + s.bucket + "/" + key
}
func (s *S3Storage) SignedURL(ctx context.Context, k, ct string) (string, error) {
	u, err := s.client.PresignedPutObject(ctx, s.bucket, s.key(k), time.Hour)
	return u.String(), err
}
