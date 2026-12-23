package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// OpenList answers every /api/fs/* call with HTTP 200; the outcome rides in
// the JSON envelope's code. These routes are fixed by OpenList's API, so only
// the server address, root path, token and optional CDN URL are configuration.
const (
	openListAPIUpload         = "/api/fs/put"
	openListAPIRemove         = "/api/fs/remove"
	openListAPIGet            = "/api/fs/get"
	openListAPISuccess        = 200
	openListAPITimeout        = 30 * time.Second
	openListErrorSnippetLimit = 300
	openListResponseLimit     = 1 << 20
)

type OpenListStorage struct{ baseURL, root, token, cdn string }

type openListEnvelope struct {
	Code    *int            `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

type openListObject struct {
	Size     int64  `json:"size"`
	IsDir    bool   `json:"is_dir"`
	Modified string `json:"modified"`
	RawURL   string `json:"raw_url"`
}

func (s *OpenListStorage) Prefix() string { return strings.Trim(s.root, "/") }

func (s *OpenListStorage) full(k string) string {
	return "/" + strings.Trim(storageKey(s.root, k), "/")
}

// openListPath percent-encodes each path segment so separators stay
// separators while reserved characters in file names survive.
func openListPath(path string) string {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func openListSnippet(text string) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	runes := []rune(text)
	if len(runes) > openListErrorSnippetLimit {
		text = string(runes[:openListErrorSnippetLimit])
	}
	return text
}

func openListError(operation, subject string, code, status int, detail string) error {
	message := "openlist " + operation + " failed"
	if subject != "" {
		message += " for " + subject
	}
	switch {
	case status != 0:
		message += fmt.Sprintf(" (HTTP %d)", status)
	case code != 0:
		message += fmt.Sprintf(" (code %d)", code)
	}
	if detail != "" {
		message += ": " + detail
	}
	return errors.New(message)
}

func openListNotFound(operation, subject string) error {
	return fmt.Errorf("%w: openlist %s for %s: object not found", ErrStorageNotFound, operation, subject)
}

// readOpenListEnvelope parses an fs API response. A non-2xx HTTP status or a
// body that is not a JSON envelope (for example a proxy login page) is a
// provider failure, never an absent object.
func readOpenListEnvelope(resp *http.Response, operation, subject string) (openListEnvelope, error) {
	var envelope openListEnvelope
	data, err := io.ReadAll(io.LimitReader(resp.Body, openListResponseLimit))
	if err != nil {
		return envelope, openListError(operation, subject, 0, resp.StatusCode, err.Error())
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return envelope, openListError(operation, subject, 0, resp.StatusCode, openListSnippet(string(data)))
	}
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Code == nil {
		return envelope, openListError(operation, subject, 0, resp.StatusCode, "unexpected response: "+openListSnippet(string(data)))
	}
	return envelope, nil
}

func (s *OpenListStorage) api(ctx context.Context, operation, endpoint string, payload any, subject string) (openListEnvelope, error) {
	var envelope openListEnvelope
	body, err := json.Marshal(payload)
	if err != nil {
		return envelope, openListError(operation, subject, 0, 0, err.Error())
	}
	apiCtx, cancel := context.WithTimeout(ctx, openListAPITimeout)
	defer cancel()
	base := strings.TrimRight(s.baseURL, "/")
	req, err := http.NewRequestWithContext(apiCtx, http.MethodPost, base+endpoint, bytes.NewReader(body))
	if err != nil {
		return envelope, openListError(operation, subject, 0, 0, err.Error())
	}
	req.Header.Set("Authorization", s.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := storageHTTPClient.Do(req)
	if err != nil {
		return envelope, openListError(operation, subject, 0, 0, err.Error())
	}
	defer resp.Body.Close()
	return readOpenListEnvelope(resp, operation, subject)
}

func openListSuccess(operation, subject string, envelope openListEnvelope) error {
	if envelope.Code != nil && *envelope.Code == openListAPISuccess {
		return nil
	}
	code := 0
	if envelope.Code != nil {
		code = *envelope.Code
	}
	return openListError(operation, subject, code, 0, openListSnippet(envelope.Message))
}

var (
	openListRawPathSuffix = regexp.MustCompile(`(?is);?\s*rawPath:.*$`)
	openListMissingReason = regexp.MustCompile(`(?i)^(?:(?:the\s+specified\s+)?(?:object|file|path|key)\s+(?:is\s+)?(?:not\s+found|(?:does\s+)?not\s+exist)|no\s+such\s+file(?:\s+or\s+directory)?)\.?$`)
)

// openListIsObjectNotFound reports whether an fs API envelope definitively
// says the object is absent. OpenList answers code 404, or code 500 from
// cloud-drive drivers. Storage-level failures ("storage not found" when no
// mount matches) and permission errors whose path happens to contain
// missing-object wording must stay on the error path, because callers delete
// photo rows on ErrStorageNotFound; only the final colon-delimited reason is
// matched after the rawPath echo is removed.
func openListIsObjectNotFound(code int, message string) bool {
	if code == http.StatusNotFound {
		return true
	}
	if code != http.StatusInternalServerError {
		return false
	}
	summary := strings.TrimSpace(openListRawPathSuffix.ReplaceAllString(message, ""))
	if summary == "" || strings.HasPrefix(strings.ToLower(summary), "failed get storage") {
		return false
	}
	reason := summary[strings.LastIndex(summary, ":")+1:]
	return openListMissingReason.MatchString(strings.TrimSpace(reason))
}

func (s *OpenListStorage) stat(ctx context.Context, k string) (*openListObject, error) {
	absolute := s.full(k)
	envelope, err := s.api(ctx, "metadata lookup", openListAPIGet, map[string]any{"path": absolute, "password": ""}, absolute)
	if err != nil {
		return nil, err
	}
	code := 0
	if envelope.Code != nil {
		code = *envelope.Code
	}
	if openListIsObjectNotFound(code, envelope.Message) {
		return nil, nil
	}
	if err := openListSuccess("metadata lookup", absolute, envelope); err != nil {
		return nil, err
	}
	data := bytes.TrimSpace(envelope.Data)
	if len(data) == 0 || string(data) == "null" || data[0] != '{' {
		return nil, openListError("metadata lookup", absolute, code, 0, "missing metadata payload")
	}
	var node openListObject
	if err := json.Unmarshal(data, &node); err != nil {
		return nil, openListError("metadata lookup", absolute, code, 0, "invalid metadata payload: "+err.Error())
	}
	return &node, nil
}

func (s *OpenListStorage) Create(ctx context.Context, k string, data []byte, ct string) (Object, error) {
	return s.CreateReader(ctx, k, bytes.NewReader(data), int64(len(data)), ct)
}

func (s *OpenListStorage) CreateReader(ctx context.Context, k string, reader io.Reader, size int64, ct string) (Object, error) {
	absolute := s.full(k)
	base := strings.TrimRight(s.baseURL, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+openListAPIUpload, reader)
	if err != nil {
		return Object{}, openListError("upload", absolute, 0, 0, err.Error())
	}
	req.Header.Set("Authorization", s.token)
	req.Header.Set("File-Path", openListPath(absolute))
	if strings.TrimSpace(ct) == "" {
		ct = "application/octet-stream"
	}
	req.Header.Set("Content-Type", ct)
	// Reprocessing, viewer copies and retries republish existing keys; without
	// overwrite OpenList refuses a target that already exists.
	req.Header.Set("Overwrite", "true")
	if size >= 0 {
		req.ContentLength = size
	}
	resp, err := storageHTTPClient.Do(req)
	if err != nil {
		return Object{}, openListError("upload", absolute, 0, 0, err.Error())
	}
	defer resp.Body.Close()
	envelope, err := readOpenListEnvelope(resp, "upload", absolute)
	if err != nil {
		return Object{}, err
	}
	if err := openListSuccess("upload", absolute, envelope); err != nil {
		return Object{}, err
	}
	return Object{Key: storageKey(s.root, k), Size: size, ModTime: time.Now()}, nil
}

func (s *OpenListStorage) Open(ctx context.Context, k string) (io.ReadCloser, Object, error) {
	absolute := s.full(k)
	node, err := s.stat(ctx, k)
	if err != nil {
		return nil, Object{}, err
	}
	if node == nil || node.IsDir {
		return nil, Object{}, openListNotFound("download", absolute)
	}
	raw := strings.TrimSpace(node.RawURL)
	if raw == "" {
		return nil, Object{}, openListError("download", absolute, 0, 0, "missing raw_url in metadata")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, Object{}, openListError("download", absolute, 0, 0, "invalid download URL")
	}
	if !parsed.IsAbs() {
		base, baseErr := url.Parse(strings.TrimRight(s.baseURL, "/") + "/")
		if baseErr != nil {
			return nil, Object{}, openListError("download", absolute, 0, 0, "invalid download URL")
		}
		parsed = base.ResolveReference(parsed)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, Object{}, openListError("download", absolute, 0, 0, "invalid download URL protocol")
	}
	// raw_url already targets the driver, a proxy route or a signed link, so
	// the OpenList API token must not travel with it.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, Object{}, openListError("download", absolute, 0, 0, err.Error())
	}
	resp, err := storageHTTPClient.Do(req)
	if err != nil {
		return nil, Object{}, openListError("download", absolute, 0, 0, err.Error())
	}
	if resp.StatusCode == http.StatusNotFound {
		_ = resp.Body.Close()
		return nil, Object{}, fmt.Errorf("%w: openlist download for %s: HTTP 404", ErrStorageNotFound, absolute)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, Object{}, openListError("download", absolute, 0, resp.StatusCode, openListSnippet(string(body)))
	}
	size := node.Size
	if size <= 0 {
		size = resp.ContentLength
	}
	return resp.Body, Object{Key: storageKey(s.root, k), Size: size, ModTime: parseTime(node.Modified)}, nil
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
	absolute := s.full(k)
	normalized := strings.Trim(absolute, "/")
	dir, name := "/", normalized
	if idx := strings.LastIndex(normalized, "/"); idx >= 0 {
		dir, name = "/"+normalized[:idx], normalized[idx+1:]
	}
	envelope, err := s.api(ctx, "delete", openListAPIRemove, map[string]any{"dir": dir, "names": []string{name}}, absolute)
	if err != nil {
		return err
	}
	code := 0
	if envelope.Code != nil {
		code = *envelope.Code
	}
	// Removing an object that is already absent is the outcome delete promises.
	if openListIsObjectNotFound(code, envelope.Message) {
		return nil
	}
	return openListSuccess("delete", absolute, envelope)
}

func (s *OpenListStorage) Meta(ctx context.Context, k string) (Object, error) {
	absolute := s.full(k)
	node, err := s.stat(ctx, k)
	if err != nil {
		return Object{}, err
	}
	if node == nil || node.IsDir {
		return Object{}, openListNotFound("metadata lookup", absolute)
	}
	return Object{Key: storageKey(s.root, k), Size: node.Size, ModTime: parseTime(node.Modified)}, nil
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
	escaped := openListPath("/" + strings.TrimLeft(storageKey(s.root, k), "/"))
	if s.cdn != "" {
		return strings.TrimRight(s.cdn, "/") + escaped
	}
	base := strings.TrimRight(s.baseURL, "/")
	if base == "" {
		return ""
	}
	return base + "/d" + escaped
}

func (s *OpenListStorage) SignedURL(_ context.Context, _ string, _ string) (string, error) {
	return "", errors.New("openlist does not support signed uploads")
}
