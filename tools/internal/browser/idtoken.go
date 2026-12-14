package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// MetadataIDToken fetches a Google-signed ID token for the pod's own service
// account from the GKE metadata server (Workload Identity). IAP accepts it as
// a bearer token from a service account that holds
// roles/iap.httpsResourceAccessor on the preview.
func MetadataIDToken(client *http.Client) func(ctx context.Context, audience string) (string, error) {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return func(ctx context.Context, audience string) (string, error) {
		u := "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?format=full&audience=" + url.QueryEscape(audience)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Metadata-Flavor", "Google")
		resp, err := client.Do(req)
		if err != nil {
			return "", fmt.Errorf("asking the metadata server for an ID token: %w", err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		if err != nil {
			return "", err
		}
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("metadata server returned HTTP %d for an ID token", resp.StatusCode)
		}
		return strings.TrimSpace(string(b)), nil
	}
}

// tokenCache keeps ID tokens per audience until shortly before they expire.
type tokenCache struct {
	mu sync.Mutex
	m  map[string]cachedToken
}

type cachedToken struct {
	tok string
	exp time.Time
}

func (c *tokenCache) get(ctx context.Context, aud string, src func(context.Context, string) (string, error)) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.m[aud]; ok && time.Until(t.exp) > 5*time.Minute {
		return t.tok, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tok, err := src(ctx, aud)
	if err != nil {
		return "", err
	}
	if c.m == nil {
		c.m = map[string]cachedToken{}
	}
	c.m[aud] = cachedToken{tok: tok, exp: jwtExpiry(tok)}
	return tok, nil
}

// jwtExpiry reads exp from a JWT without verifying it (the token came from
// the metadata server; we only need to know when to ask again). Unknown
// expiry means ten minutes.
func jwtExpiry(tok string) time.Time {
	fallback := time.Now().Add(10 * time.Minute)
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return fallback
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return fallback
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(b, &claims) != nil || claims.Exp == 0 {
		return fallback
	}
	return time.Unix(claims.Exp, 0)
}
