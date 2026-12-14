package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// SignedJWT makes the credential IAP accepts on a Cloud Run service that
// has IAP switched on directly: a JWT signed as the server's own service
// account whose audience is that service's address. (IAP refuses a Google
// ID token whose audience is the service's address, "Invalid JWT audience";
// an ID token only passes with an OAuth client ID as its audience.)
//
// The JWT is good for one test version only, so an app that reads the
// header it arrives in cannot use it anywhere else.
//
// Signing goes through the IAM Credentials API, which needs the account to
// hold roles/iam.serviceAccountTokenCreator on itself (signJwt). No key
// file is involved.
type SignedJWT struct {
	// Client makes the calls; nil means a client with a 10s timeout.
	Client *http.Client
	// MetadataURL and IAMURL are for tests; empty means Google's.
	MetadataURL string
	IAMURL      string
	// TTL is how long a JWT lasts; IAP allows at most an hour (the default).
	TTL time.Duration

	mu    sync.Mutex
	email string
}

func (s *SignedJWT) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (s *SignedJWT) metadata(ctx context.Context, path string) ([]byte, error) {
	base := s.MetadataURL
	if base == "" {
		base = "http://metadata.google.internal"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/computeMetadata/v1/instance/service-accounts/default/"+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := s.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("asking the metadata server for %s: %w", path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the metadata server returned HTTP %d for %s", resp.StatusCode, path)
	}
	return b, nil
}

// Token implements IDToken. audience is the test version's origin; the JWT
// covers every path under it.
func (s *SignedJWT) Token(ctx context.Context, audience string) (string, error) {
	s.mu.Lock()
	email := s.email
	s.mu.Unlock()
	if email == "" {
		b, err := s.metadata(ctx, "email")
		if err != nil {
			return "", err
		}
		if email = strings.TrimSpace(string(b)); !strings.Contains(email, "@") {
			return "", fmt.Errorf("the metadata server gave no service account email")
		}
		s.mu.Lock()
		s.email = email
		s.mu.Unlock()
	}
	b, err := s.metadata(ctx, "token")
	if err != nil {
		return "", err
	}
	var access struct {
		AccessToken string `json:"access_token"`
	}
	if json.Unmarshal(b, &access) != nil || access.AccessToken == "" {
		return "", fmt.Errorf("the metadata server gave no access token")
	}
	ttl := s.TTL
	if ttl <= 0 || ttl > time.Hour {
		ttl = time.Hour
	}
	now := time.Now()
	claims, _ := json.Marshal(map[string]any{
		"iss": email, "sub": email,
		"aud": strings.TrimSuffix(audience, "/") + "/*",
		"iat": now.Unix(), "exp": now.Add(ttl).Unix(),
	})
	body, _ := json.Marshal(map[string]string{"payload": string(claims)})
	iam := s.IAMURL
	if iam == "" {
		iam = "https://iamcredentials.googleapis.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		iam+"/v1/projects/-/serviceAccounts/"+url.PathEscape(email)+":signJwt", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+access.AccessToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client().Do(req)
	if err != nil {
		return "", fmt.Errorf("asking IAM to sign a JWT as %s: %w", email, err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		hint := ""
		if resp.StatusCode == http.StatusForbidden {
			hint = fmt.Sprintf(" (%s needs roles/iam.serviceAccountTokenCreator on itself, and the IAM Service Account Credentials API on)", email)
		}
		return "", fmt.Errorf("IAM returned HTTP %d signing a JWT as %s%s: %s", resp.StatusCode, email, hint, snippet(out))
	}
	var signed struct {
		SignedJWT string `json:"signedJwt"`
	}
	if json.Unmarshal(out, &signed) != nil || signed.SignedJWT == "" {
		return "", fmt.Errorf("IAM returned no signed JWT")
	}
	return signed.SignedJWT, nil
}

// snippet is the start of a response body, on one line, for a log.
func snippet(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}
