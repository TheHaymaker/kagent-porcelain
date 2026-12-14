package preview

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// MetadataIDToken asks the metadata server (GKE Workload Identity, Cloud
// Run, Compute Engine) for an ID token as the server's service account. IAP
// accepts it as a bearer token when that account holds
// roles/iap.httpsResourceAccessor on the test version.
func MetadataIDToken(client *http.Client) IDToken {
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
			return "", fmt.Errorf("the metadata server returned HTTP %d for an ID token", resp.StatusCode)
		}
		return strings.TrimSpace(string(b)), nil
	}
}

// jwtExpiry reads exp from a token the metadata server issued, without
// verifying it: it only decides when to ask again. Unknown means ten minutes.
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
