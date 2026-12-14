package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"io"
	"io/fs"
	"log"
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

type OpenListStorage struct{ baseURL, root, token, upload, download, list, delete, meta, pathField, cdn string }

func (s *OpenListStorage) Prefix() string { return strings.Trim(s.root, "/") }
func (s *OpenListStorage) pathFieldName() string {
	if name := strings.TrimSpace(s.pathField); name != "" {
		return name
	}
	return "path"
}
func (s *OpenListStorage) full(k string) string {
	return "/" + strings.Trim(storageKey(s.root, k), "/")
}
func openListPath(path string) string {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}
func (s *OpenListStorage) request(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.baseURL, "/")+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", s.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return storageHTTPClient.Do(req)
}
func (s *OpenListStorage) Create(ctx context.Context, k string, d []byte, ct string) (Object, error) {
	return s.CreateReader(ctx, k, bytes.NewReader(d), int64(len(d)), ct)
}
func (s *OpenListStorage) CreateReader(ctx context.Context, k string, reader io.Reader, size int64, ct string) (Object, error) {
	endpoint := s.upload
	if endpoint == "" {
		endpoint = "/api/fs/put"
	}
	req, err := http.NewRequestWithContext(ctx, "PUT", strings.TrimRight(s.baseURL, "/")+endpoint, reader)
	if err != nil {
		return Object{}, err
	}
	req.Header.Set("Authorization", s.token)
	// OpenList unescapes this header once. Encode each segment so separators
	// remain path separators while reserved characters in filenames survive.
	req.Header.Set("File-Path", openListPath(s.full(k)))
	req.Header.Set("Content-Type", ct)
	if size >= 0 {
		req.ContentLength = size
	}
	resp, err := storageHTTPClient.Do(req)
	if err != nil {
		return Object{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return Object{}, s.responseError("upload", s.full(k), resp)
	}
	if err := s.validateResponse("upload", s.full(k), resp.Body); err != nil {
		return Object{}, err
	}
	return Object{Key: storageKey(s.root, k), Size: size, ModTime: time.Now()}, nil
}
func (s *OpenListStorage) Open(ctx context.Context, k string) (io.ReadCloser, Object, error) {
	endpoint := s.download
	if endpoint == "" {
		endpoint = "/d" + s.full(k)
	} else {
		endpoint += "?" + url.QueryEscape(s.pathFieldName()) + "=" + url.QueryEscape(s.full(k))
	}
	resp, err := s.request(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, Object{}, err
	}
	if resp.StatusCode >= 300 {
		err := s.responseError("get", s.full(k), resp)
		_ = resp.Body.Close()
		if s.download == "" && !errors.Is(err, ErrStorageNotFound) {
			rawURL, rawErr := s.rawURL(ctx, k)
			if rawErr != nil {
				err = fmt.Errorf("%w; raw_url lookup: %v", err, rawErr)
			} else if rawReader, rawResp, fetchErr := s.openRawURL(ctx, rawURL); fetchErr == nil {
				return rawReader, Object{Key: storageKey(s.root, k), Size: rawResp.ContentLength, ModTime: time.Time{}}, nil
			} else {
				err = fmt.Errorf("%w; raw_url fallback: %v", err, fetchErr)
			}
		}
		return nil, Object{}, err
	}
	return resp.Body, Object{Key: storageKey(s.root, k), Size: resp.ContentLength, ModTime: time.Time{}}, nil
}

func (s *OpenListStorage) openRawURL(ctx context.Context, rawURL string) (io.ReadCloser, *http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, err
	}
	// OpenList may return an authenticated API URL instead of a public link.
	// Only forward the token to the configured OpenList host, never to a
	// third-party URL returned by a storage driver.
	if target, targetErr := url.Parse(rawURL); targetErr == nil {
		if base, baseErr := url.Parse(strings.TrimRight(s.baseURL, "/")); baseErr == nil &&
			strings.EqualFold(target.Scheme, base.Scheme) && strings.EqualFold(target.Host, base.Host) {
			req.Header.Set("Authorization", s.token)
		}
	}
	resp, err := storageHTTPClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode >= 300 {
		err := s.responseError("raw_url", rawURL, resp)
		_ = resp.Body.Close()
		return nil, nil, err
	}
	return resp.Body, resp, nil
}

func (s *OpenListStorage) rawURL(ctx context.Context, k string) (string, error) {
	endpoint := s.meta
	if endpoint == "" {
		endpoint = "/api/fs/get"
	}
	payload, _ := json.Marshal(map[string]any{s.pathFieldName(): s.full(k), "password": "", "page": 1, "per_page": 0, "refresh": false})
	resp, err := s.request(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", s.responseError("meta", s.full(k), resp)
	}
	var body struct {
		Code    *int   `json:"code"`
		Message string `json:"message"`
		Data    struct {
			RawURL string `json:"raw_url"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", fmt.Errorf("openlist meta decode: %w", err)
	}
	if err := s.responsePayloadError("meta", s.full(k), body.Code, body.Message); err != nil {
		return "", err
	}
	if strings.TrimSpace(body.Data.RawURL) == "" {
		return "", errors.New("openlist meta: response did not include raw_url")
	}
	rawURL, err := url.Parse(body.Data.RawURL)
	if err != nil {
		return "", fmt.Errorf("openlist meta raw_url: %w", err)
	}
	if !rawURL.IsAbs() {
		base, err := url.Parse(strings.TrimRight(s.baseURL, "/"))
		if err != nil {
			return "", fmt.Errorf("openlist base URL: %w", err)
		}
		rawURL = base.ResolveReference(rawURL)
	}
	return rawURL.String(), nil
}

func (s *OpenListStorage) responseError(operation, path string, resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	message := strings.TrimSpace(string(body))
	if message == "" {
		message = "no response body"
	}
	log.Printf("[storage/openlist] %s %s failed: %s (%s)", operation, path, resp.Status, message)
	// A bare 404 may be a misrouted base URL rather than a missing file. Only
	// an explicit provider code in the error body counts as object-missing;
	// a message that merely mentions the phrase (for example "permission
	// denied: rawPath: /object not found") stays a provider error.
	if openListErrorBodyMissing(resp.StatusCode, message) {
		return fmt.Errorf("%w: openlist %s: %s: %s", ErrStorageNotFound, operation, resp.Status, message)
	}
	return fmt.Errorf("openlist %s: %s: %s", operation, resp.Status, message)
}

// openListErrorBodyMissing reports whether a non-2xx OpenList response body
// itself names a missing file. A download proxy may forward the storage
// driver's error document, which carries the explicit code even though the
// HTTP status is not 404. A 404 may also repeat the provider JSON envelope;
// only an envelope that passes openListMissingPayload counts there, so a bare
// routing 404 stays ambiguous.
func openListErrorBodyMissing(status int, body string) bool {
	lower := strings.ToLower(body)
	if strings.Contains(lower, "<code>filenotfound</code>") ||
		strings.Contains(lower, `"code":"filenotfound"`) ||
		strings.Contains(lower, `"code": "filenotfound"`) {
		return true
	}
	if status != http.StatusNotFound {
		return false
	}
	var payload struct {
		Code    *int   `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(body), &payload) != nil || payload.Code == nil {
		return false
	}
	return openListMissingPayload(*payload.Code, payload.Message)
}

// openListMissingPayload reports whether a successful OpenList JSON envelope
// explicitly names a missing object. OpenList can answer HTTP 200 while the
// body reports the miss: provider code 404, or driver code 500 with the exact
// message "object not found". Only those answers qualify. A rejection whose
// message merely contains the phrase, another status code, or a 5xx carried
// over a failed HTTP response stays a provider error, because callers delete
// photo rows on ErrStorageNotFound.
func openListMissingPayload(code int, message string) bool {
	switch code {
	case http.StatusNotFound:
		return true
	case http.StatusInternalServerError:
		switch strings.ToLower(strings.TrimSpace(message)) {
		case "object not found", "file not found", "file is notfound", "filenotfound":
			return true
		}
	}
	return false
}

// validateResponse catches OpenList's common HTTP-200 business errors. Some
// storage drivers report failures in a JSON {code,message} envelope rather
// than through the HTTP status, so treating every 2xx response as a completed
// upload would enqueue processing for an object that was never created.
func (s *OpenListStorage) validateResponse(operation, path string, reader io.Reader) error {
	data, err := io.ReadAll(io.LimitReader(reader, 4096))
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return err
	}
	var payload struct {
		Code    *int   `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &payload) != nil {
		// Compatible OpenList variants may reply with an empty/plain success
		// body. Only a valid JSON envelope is authoritative here.
		return nil
	}
	return s.responsePayloadError(operation, path, payload.Code, payload.Message)
}

func (s *OpenListStorage) responsePayloadError(operation, path string, code *int, message string) error {
	if code == nil || (*code >= 200 && *code < 300) {
		return nil
	}
	message = strings.TrimSpace(message)
	if openListMissingPayload(*code, message) {
		return fmt.Errorf("%w: openlist %s: provider code %d: %s", ErrStorageNotFound, operation, *code, message)
	}
	if message == "" {
		message = "no provider error message"
	}
	err := fmt.Errorf("openlist %s: provider code %d: %s", operation, *code, message)
	log.Printf("[storage/openlist] %s %s failed: %v", operation, path, err)
	return err
}
func (s *OpenListStorage) Get(ctx context.Context, k string) ([]byte, error) {
	reader, _, err := s.Open(ctx, k)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}
func (s *OpenListStorage) Delete(ctx context.Context, k string) error {
	endpoint := s.delete
	if endpoint == "" {
		endpoint = "/api/fs/remove"
	}
	normalized := strings.Trim(s.full(k), "/")
	idx := strings.LastIndex(normalized, "/")
	dir, name := "/", normalized
	if idx >= 0 {
		dir, name = "/"+normalized[:idx], normalized[idx+1:]
	}
	payload, _ := json.Marshal(map[string]any{"dir": dir, "names": []string{name}})
	resp, err := s.request(ctx, "POST", endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return s.responseError("delete", s.full(k), resp)
	}
	return s.validateResponse("delete", s.full(k), resp.Body)
}
func (s *OpenListStorage) Meta(ctx context.Context, k string) (Object, error) {
	endpoint := s.meta
	if endpoint == "" {
		endpoint = "/api/fs/get"
	}
	payload, _ := json.Marshal(map[string]any{s.pathFieldName(): s.full(k), "password": "", "page": 1, "per_page": 0, "refresh": false})
	resp, err := s.request(ctx, "POST", endpoint, bytes.NewReader(payload))
	if err != nil {
		return Object{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return Object{}, s.responseError("meta", s.full(k), resp)
	}
	var body struct {
		Code    *int   `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Size     int64  `json:"size"`
			Modified string `json:"modified"`
			RawURL   string `json:"raw_url"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return Object{}, fmt.Errorf("openlist meta decode: %w", err)
	}
	if err := s.responsePayloadError("meta", s.full(k), body.Code, body.Message); err != nil {
		return Object{}, err
	}
	return Object{Key: storageKey(s.root, k), Size: body.Data.Size, ModTime: parseTime(body.Data.Modified)}, nil
}
func parseTime(value string) time.Time {
	value = strings.ReplaceAll(strings.TrimSpace(value), "\u202f", " ")
	for _, layout := range []string{
		time.RFC3339,
		"Jan 2, 2006, 3:04:05 PM -07",
		"Jan 2, 2006, 3:04:05 PM MST",
	} {
		if t, err := time.Parse(layout, value); err == nil {
			return t
		}
	}
	return time.Time{}
}
func (s *OpenListStorage) PublicURL(k string) string {
	if s.cdn != "" {
		return strings.TrimRight(s.cdn, "/") + "/" + storageKey(s.root, k)
	}
	return strings.TrimRight(s.baseURL, "/") + "/d" + s.full(k)
}
func (s *OpenListStorage) SignedURL(_ context.Context, _ string, _ string) (string, error) {
	return "", errors.New("openlist does not support signed uploads")
}
