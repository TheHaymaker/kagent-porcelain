// Package evidence reads the screenshots checks cite as evidence (P2.9).
//
// browser-mcp keeps each screenshot in a Cloud Storage bucket as
// screenshots/<sha256 hex>.png, created once and never overwritten. A
// check (the Verifier's, through work_report) cites it as "sha256:<hex>".
// The server reads it back here and checks the bytes against the ref, so
// what it serves is exactly what the check cited.
package evidence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// MaxBytes bounds one piece of evidence: browser-mcp's screenshot limit.
const MaxBytes = 4 << 20

// ErrNotFound means the bucket holds no evidence for the ref.
var ErrNotFound = errors.New("evidence not found")

var refRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ValidRef reports whether ref is "sha256:" and 64 lowercase hex digits.
func ValidRef(ref string) bool { return refRe.MatchString(ref) }

// Object is where browser-mcp keeps the screenshot for ref.
func Object(ref string) string { return "screenshots/" + strings.TrimPrefix(ref, "sha256:") + ".png" }

// Store reads evidence by ref.
type Store interface {
	Get(ctx context.Context, ref string) (data []byte, contentType string, err error)
}

// GCS reads evidence from a Cloud Storage bucket with the JSON API.
type GCS struct {
	Bucket string
	// HTTP carries the server's Google credentials.
	HTTP *http.Client
	// BaseURL defaults to https://storage.googleapis.com.
	BaseURL string
}

// Get returns the PNG for ref, checked against it.
func (g *GCS) Get(ctx context.Context, ref string) ([]byte, string, error) {
	if !ValidRef(ref) {
		return nil, "", fmt.Errorf("evidence ref %q is not sha256:<64 hex>", ref)
	}
	base := g.BaseURL
	if base == "" {
		base = "https://storage.googleapis.com"
	}
	u := base + "/storage/v1/b/" + url.PathEscape(g.Bucket) + "/o/" + url.PathEscape(Object(ref)) + "?alt=media"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	hc := g.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("reading evidence: %w", err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, "", ErrNotFound
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return nil, "", fmt.Errorf("reading evidence: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("reading evidence: %w", err)
	}
	if len(data) > MaxBytes {
		return nil, "", fmt.Errorf("evidence %s is larger than %d bytes", ref, MaxBytes)
	}
	if err := Verify(ref, data); err != nil {
		return nil, "", err
	}
	return data, "image/png", nil
}

// Verify checks that data hashes to ref.
func Verify(ref string, data []byte) error {
	sum := sha256.Sum256(data)
	if "sha256:"+hex.EncodeToString(sum[:]) != ref {
		return fmt.Errorf("evidence for %s does not match its ref", ref)
	}
	return nil
}

// Cites reports whether v (a check's evidence or a task's report, as
// decoded JSON) mentions ref anywhere, as a whole string value.
func Cites(v any, ref string) bool {
	switch x := v.(type) {
	case string:
		return x == ref
	case map[string]any:
		for _, e := range x {
			if Cites(e, ref) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if Cites(e, ref) {
				return true
			}
		}
	case []string:
		for _, e := range x {
			if e == ref {
				return true
			}
		}
	}
	return false
}
