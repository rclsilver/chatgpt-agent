// Package immich is a small read-only client for the Immich API.
//
// Request and response shapes follow the OpenAPI spec of Immich v3.4.2, the
// version deployed in home-deployment-kubernetes (apps/mediacenter.app.immich.*).
// Only GET endpoints plus POST /api/search/metadata (a read-only query) are used.
package immich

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
	"strconv"
	"strings"
	"time"
)

var (
	// ErrUpstream wraps any transport error, unexpected status (5xx, 401, 403…)
	// or unreadable answer from Immich.
	ErrUpstream = errors.New("immich unavailable")
	// ErrNotFound is returned when Immich answers 404.
	ErrNotFound = errors.New("immich: not found")
	// ErrNoRendition is returned by Stream when Immich answers a redirect
	// instead of the requested rendition. Immich v3.4.2 does this for
	// ?size=fullsize whenever no fullsize file exists (it only exists for
	// non-web formats such as HEIC/RAW, and only when enabled in the server
	// settings). It wraps ErrNotFound: errors.Is(err, ErrNotFound) is true.
	ErrNoRendition = fmt.Errorf("immich: rendition unavailable: %w", ErrNotFound)
	// ErrInvalidID is returned, before any request, when an id is not a UUID.
	ErrInvalidID = errors.New("immich: invalid id")
	// ErrInvalidPath is returned by Stream, before any request, when path is
	// not an absolute Immich API path ("/api/…", no ".." segment). It guards
	// against the API key being sent to another host or endpoint.
	ErrInvalidPath = errors.New("immich: invalid path")
)

const (
	peoplePageSize = 100
	assetsPageSize = 60
	maxJSONBytes   = 16 << 20
)

// uuidRE matches the canonical 8-4-4-4-12 hex form only (no braces, no urn:).
var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// CheckID returns an error wrapping ErrInvalidID unless id is a UUID, the form
// of every Immich person and asset id.
func CheckID(id string) error { return checkID(id) }

func checkID(id string) error {
	if !uuidRE.MatchString(id) {
		return fmt.Errorf("%w: %q", ErrInvalidID, id)
	}
	return nil
}

// Client talks to one Immich server with one API key.
type Client struct {
	base   string
	apiKey string
	hc     *http.Client
}

// New returns a client for baseURL (e.g. "https://photos.example.net"),
// authenticating with the x-api-key header. hc may be nil.
//
// Redirects are never followed: the API key is not forwarded elsewhere, and a
// redirect from /thumbnail?size=fullsize (Immich's way of saying "no fullsize
// rendition, use preview/original") must not silently become a downgrade.
func New(baseURL, apiKey string, hc *http.Client) *Client {
	var c http.Client
	if hc != nil {
		c = *hc
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: strings.TrimRight(baseURL, "/"), apiKey: apiKey, hc: &c}
}

// Person is a named person known to Immich face recognition.
type Person struct {
	ID, Name string
}

// Asset is the subset of an Immich asset the service needs.
type Asset struct {
	ID, OriginalMimeType, OriginalFileName string
	FileSize                               int64     // exifInfo.fileSizeInByte, 0 if unknown
	TakenAt                                time.Time // localDateTime (wall clock, tagged UTC)
}

type assetDTO struct {
	ID               string    `json:"id"`
	OriginalMimeType string    `json:"originalMimeType"`
	OriginalFileName string    `json:"originalFileName"`
	LocalDateTime    time.Time `json:"localDateTime"`
	ExifInfo         *struct {
		FileSizeInByte *int64 `json:"fileSizeInByte"`
	} `json:"exifInfo"`
}

func (d assetDTO) asset() Asset {
	a := Asset{
		ID:               d.ID,
		OriginalMimeType: d.OriginalMimeType,
		OriginalFileName: d.OriginalFileName,
		TakenAt:          d.LocalDateTime,
	}
	if d.ExifInfo != nil && d.ExifInfo.FileSizeInByte != nil {
		a.FileSize = *d.ExifInfo.FileSizeInByte
	}
	return a
}

// ListPeople returns one page (1-based) of visible people, skipping unnamed ones.
func (c *Client) ListPeople(ctx context.Context, page int) (people []Person, hasNext bool, err error) {
	q := url.Values{
		"withHidden": {"false"},
		"page":       {strconv.Itoa(page)},
		"size":       {strconv.Itoa(peoplePageSize)},
	}
	var out struct {
		People      []personDTO `json:"people"`
		HasNextPage bool        `json:"hasNextPage"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/people?"+q.Encode(), nil, &out); err != nil {
		return nil, false, err
	}
	return namedPeople(out.People), out.HasNextPage, nil
}

// SearchPeople returns the visible people whose name matches name (Immich
// does the matching), skipping unnamed ones. Immich v3.4.2
// GET /api/search/person answers a bare, unpaginated array.
func (c *Client) SearchPeople(ctx context.Context, name string) ([]Person, error) {
	q := url.Values{
		"name":       {name},
		"withHidden": {"false"},
	}
	var out []personDTO
	if err := c.doJSON(ctx, http.MethodGet, "/api/search/person?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return namedPeople(out), nil
}

type personDTO struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func namedPeople(dtos []personDTO) []Person {
	people := make([]Person, 0, len(dtos))
	for _, p := range dtos {
		if p.Name == "" {
			continue
		}
		people = append(people, Person{ID: p.ID, Name: p.Name})
	}
	return people
}

// PersonAssets returns one page (1-based) of a person's photos, newest first.
// nextPage is 0 when there is no further page.
//
// It uses the legacy (pre-v3.2 "filter"/"cursor") shape of MetadataSearchDto,
// which Immich v3.4.2 marks deprecated but still serves with page numbers.
func (c *Client) PersonAssets(ctx context.Context, personID string, page int) ([]Asset, int, error) {
	if err := checkID(personID); err != nil {
		return nil, 0, err
	}
	body := struct {
		PersonIDs []string `json:"personIds"`
		Type      string   `json:"type"`
		Page      int      `json:"page"`
		Size      int      `json:"size"`
		Order     string   `json:"order"`
		WithExif  bool     `json:"withExif"`
	}{[]string{personID}, "IMAGE", page, assetsPageSize, "desc", true}
	var out struct {
		Assets struct {
			Items    []assetDTO `json:"items"`
			NextPage *string    `json:"nextPage"`
		} `json:"assets"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/search/metadata", body, &out); err != nil {
		return nil, 0, err
	}
	assets := make([]Asset, len(out.Assets.Items))
	for i, d := range out.Assets.Items {
		assets[i] = d.asset()
	}
	next := 0
	if np := out.Assets.NextPage; np != nil && *np != "" {
		n, err := strconv.Atoi(*np)
		if err != nil || n < 1 {
			return nil, 0, fmt.Errorf("%w: bad nextPage %q", ErrUpstream, *np)
		}
		next = n
	}
	return assets, next, nil
}

// GetAsset returns one asset's metadata.
func (c *Client) GetAsset(ctx context.Context, id string) (Asset, error) {
	if err := checkID(id); err != nil {
		return Asset{}, err
	}
	var d assetDTO
	if err := c.doJSON(ctx, http.MethodGet, "/api/assets/"+id, nil, &d); err != nil {
		return Asset{}, err
	}
	return d.asset(), nil
}

// PersonThumbnailPath is the path of a person's face thumbnail.
func PersonThumbnailPath(id string) (string, error) {
	if err := checkID(id); err != nil {
		return "", err
	}
	return "/api/people/" + id + "/thumbnail", nil
}

// AssetThumbnailPath is the path of an asset's small thumbnail (grid view).
func AssetThumbnailPath(id string) (string, error) {
	if err := checkID(id); err != nil {
		return "", err
	}
	return "/api/assets/" + id + "/thumbnail?size=thumbnail", nil
}

// AssetOriginalPath is the path of an asset's original file.
func AssetOriginalPath(id string) (string, error) {
	if err := checkID(id); err != nil {
		return "", err
	}
	return "/api/assets/" + id + "/original", nil
}

// AssetFullsizePath is the path of an asset's full-resolution JPEG rendition.
// Immich answers a redirect (not the image) when the original is web-supported
// or when no fullsize rendition exists; Stream reports that as ErrNoRendition.
func AssetFullsizePath(id string) (string, error) {
	if err := checkID(id); err != nil {
		return "", err
	}
	return "/api/assets/" + id + "/thumbnail?size=fullsize", nil
}

// Stream GETs path (from one of the *Path helpers) for binary passthrough.
// The caller must close the response body. It returns ErrInvalidPath (no
// request made) unless path starts with "/api/" and has no ".." segment,
// ErrNoRendition on any redirect, ErrNotFound on 404, and ErrUpstream on other
// non-2xx answers or transport errors.
func (c *Client) Stream(ctx context.Context, path string) (*http.Response, error) {
	if !validAPIPath(path) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidPath, path)
	}
	resp, err := c.do(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		loc := resp.Header.Get("Location")
		drain(resp)
		return nil, fmt.Errorf("%w: %s redirects to %q", ErrNoRendition, path, loc)
	}
	if err := statusErr(resp, path); err != nil {
		drain(resp)
		return nil, err
	}
	return resp, nil
}

func validAPIPath(path string) bool {
	if !strings.HasPrefix(path, "/api/") {
		return false
	}
	p, _, _ := strings.Cut(path, "?")
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." {
			return false
		}
	}
	return true
}

func (c *Client) doJSON(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	ct := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, ct = bytes.NewReader(b), "application/json"
	}
	resp, err := c.do(ctx, method, path, body, ct)
	if err != nil {
		return err
	}
	defer drain(resp)
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return fmt.Errorf("%w: %s %s: unexpected redirect (%d)", ErrUpstream, method, path, resp.StatusCode)
	}
	if err := statusErr(resp, path); err != nil {
		return err
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJSONBytes)).Decode(out); err != nil {
		return fmt.Errorf("%w: %s %s: decode: %v", ErrUpstream, method, path, err)
	}
	return nil
}

func (c *Client) do(ctx context.Context, method, path string, body io.Reader, contentType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-api-key", c.apiKey)
	req.Header.Set("Accept", "application/json, */*")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s %s: %v", ErrUpstream, method, path, err)
	}
	return resp, nil
}

func statusErr(resp *http.Response, path string) error {
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrNotFound, path)
	default:
		return fmt.Errorf("%w: %s: status %d", ErrUpstream, path, resp.StatusCode)
	}
}

// drain discards a bounded amount of the body so the connection can be reused.
func drain(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
}
