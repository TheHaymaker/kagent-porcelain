package browser

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Evidence keeps screenshots in a Cloud Storage bucket, so a check's cited
// screenshot outlives the browser session and the pod. The Workbench server
// reads them back (EvidenceService) for the goal's people only.
type Evidence struct {
	// Bucket is the bucket name.
	Bucket string
	// HTTP is an authenticated client (Workload Identity) allowed to
	// create objects in the bucket.
	HTTP *http.Client
	// BaseURL is the Cloud Storage endpoint; empty means
	// https://storage.googleapis.com.
	BaseURL string
}

// EvidenceObject is the object a screenshot with this sha256 is kept as. The
// server reads the same name.
func EvidenceObject(sum []byte) string {
	return "screenshots/" + hex.EncodeToString(sum) + ".png"
}

// Put stores the PNG create-only: an object already there (412) has these
// very bytes, since the name is their hash.
func (e *Evidence) Put(ctx context.Context, sum, png []byte) error {
	base := e.BaseURL
	if base == "" {
		base = "https://storage.googleapis.com"
	}
	u := base + "/upload/storage/v1/b/" + url.PathEscape(e.Bucket) + "/o?uploadType=media&ifGenerationMatch=0&name=" + url.QueryEscape(EvidenceObject(sum))
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(png))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "image/png")
	hc := e.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusPreconditionFailed {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("storing the screenshot in gs://%s: HTTP %d", e.Bucket, resp.StatusCode)
	}
	return nil
}
