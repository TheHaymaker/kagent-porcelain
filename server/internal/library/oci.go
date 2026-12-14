package library

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// OCI media types.
const (
	MediaManifest = "application/vnd.oci.image.manifest.v1+json"
	MediaConfig   = "application/vnd.oci.image.config.v1+json"
	MediaLayer    = "application/vnd.oci.image.layer.v1.tar+gzip"
)

// ManifestFile is where every artifact carries its Library manifest.
const ManifestFile = "workbench-library.json"

// Blob is one piece of an artifact, addressed by its digest.
type Blob struct {
	MediaType string
	Digest    string
	Data      []byte
}

// Artifact is a built OCI image: a config, layers, and the manifest that
// ties them together. Its digest is the manifest's.
type Artifact struct {
	Config   Blob
	Layers   []Blob
	Manifest []byte
	Digest   string
}

// OCIPusher stores artifacts in a registry (Artifact Registry in production).
// Push uploads the artifact under repository:tag and returns its digest; the
// Library only ever refers to it by that digest.
type OCIPusher interface {
	Push(ctx context.Context, repository, tag string, a Artifact) (digest string, err error)
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// BuildArtifact packs files into a single-layer OCI image. The build is
// deterministic (sorted entries, fixed times and owners), so the same content
// always has the same digest. A skill's layer is laid out as an Agent Plugins
// package, exactly as agents/image/skills.Dockerfile builds it, so kagent can
// mount it as AgentTemplate.spec.plugins[].source.oci.
func BuildArtifact(files map[string]string, annotations map[string]string) (Artifact, error) {
	var tarBuf bytes.Buffer
	tw := tar.NewWriter(&tarBuf)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	dirs := map[string]bool{}
	epoch := time.Unix(0, 0).UTC()
	for _, n := range names {
		parts := strings.Split(n, "/")
		for i := 1; i < len(parts); i++ {
			d := strings.Join(parts[:i], "/") + "/"
			if dirs[d] {
				continue
			}
			dirs[d] = true
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d, Mode: 0o755, ModTime: epoch, Format: tar.FormatPAX}); err != nil {
				return Artifact{}, err
			}
		}
		body := []byte(files[n])
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: n, Mode: 0o644, Size: int64(len(body)), ModTime: epoch, Format: tar.FormatPAX}); err != nil {
			return Artifact{}, err
		}
		if _, err := tw.Write(body); err != nil {
			return Artifact{}, err
		}
	}
	if err := tw.Close(); err != nil {
		return Artifact{}, err
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(tarBuf.Bytes()); err != nil {
		return Artifact{}, err
	}
	if err := zw.Close(); err != nil {
		return Artifact{}, err
	}
	layer := Blob{MediaType: MediaLayer, Data: gz.Bytes(), Digest: digestOf(gz.Bytes())}
	cfg, err := json.Marshal(map[string]any{
		"architecture": "amd64", "os": "linux",
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{digestOf(tarBuf.Bytes())}},
	})
	if err != nil {
		return Artifact{}, err
	}
	config := Blob{MediaType: MediaConfig, Data: cfg, Digest: digestOf(cfg)}
	desc := func(b Blob) map[string]any {
		return map[string]any{"mediaType": b.MediaType, "digest": b.Digest, "size": len(b.Data)}
	}
	manifest, err := json.Marshal(map[string]any{
		"schemaVersion": 2, "mediaType": MediaManifest, "config": desc(config),
		"layers": []any{desc(layer)}, "annotations": annotations,
	})
	if err != nil {
		return Artifact{}, err
	}
	return Artifact{Config: config, Layers: []Blob{layer}, Manifest: manifest, Digest: digestOf(manifest)}, nil
}

// MemoryPusher keeps artifacts in memory, for tests and development.
type MemoryPusher struct {
	mu        sync.Mutex
	Artifacts map[string]Artifact // repository@digest → artifact
	Tags      map[string]string   // repository:tag → digest
	Fail      error
}

// Push implements OCIPusher.
func (m *MemoryPusher) Push(_ context.Context, repository, tag string, a Artifact) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Fail != nil {
		return "", m.Fail
	}
	if m.Artifacts == nil {
		m.Artifacts, m.Tags = map[string]Artifact{}, map[string]string{}
	}
	m.Artifacts[repository+"@"+a.Digest] = a
	m.Tags[repository+":"+tag] = a.Digest
	return a.Digest, nil
}

// Registry pushes to an OCI distribution registry over its HTTP API
// (Artifact Registry's Docker endpoint, e.g. europe-docker.pkg.dev). The
// client carries the credentials: for Artifact Registry, a Google client
// whose OAuth access token is sent as a bearer token.
type Registry struct {
	Client *http.Client
	// PlainHTTP talks http instead of https, for tests.
	PlainHTTP bool
}

// Push implements OCIPusher with the distribution API: each blob is checked
// with HEAD and uploaded monolithically (POST then PUT) only if missing, then
// the manifest is PUT under the tag.
func (r *Registry) Push(ctx context.Context, repository, tag string, a Artifact) (string, error) {
	host, name, ok := strings.Cut(repository, "/")
	if !ok || host == "" || name == "" {
		return "", fmt.Errorf("oci: repository %q must be host/name", repository)
	}
	scheme := "https"
	if r.PlainHTTP {
		scheme = "http"
	}
	base := scheme + "://" + host + "/v2/" + name
	for _, b := range append([]Blob{a.Config}, a.Layers...) {
		if err := r.pushBlob(ctx, base, scheme+"://"+host, b); err != nil {
			return "", err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, base+"/manifests/"+url.PathEscape(tag), bytes.NewReader(a.Manifest))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", MediaManifest)
	resp, err := r.do(req, http.StatusCreated)
	if err != nil {
		return "", fmt.Errorf("oci: put manifest: %w", err)
	}
	if got := resp.Header.Get("Docker-Content-Digest"); got != "" && got != a.Digest {
		return "", fmt.Errorf("oci: registry stored manifest as %s, expected %s", got, a.Digest)
	}
	return a.Digest, nil
}

func (r *Registry) pushBlob(ctx context.Context, base, origin string, b Blob) error {
	head, err := http.NewRequestWithContext(ctx, http.MethodHead, base+"/blobs/"+b.Digest, nil)
	if err != nil {
		return err
	}
	if _, err := r.do(head, http.StatusOK); err == nil {
		return nil
	}
	start, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/blobs/uploads/", nil)
	if err != nil {
		return err
	}
	resp, err := r.do(start, http.StatusAccepted)
	if err != nil {
		return fmt.Errorf("oci: start upload: %w", err)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.Header.Get("Location") == "" {
		return errors.New("oci: registry gave no upload location")
	}
	if !loc.IsAbs() {
		o, _ := url.Parse(origin)
		loc = o.ResolveReference(loc)
	}
	q := loc.Query()
	q.Set("digest", b.Digest)
	loc.RawQuery = q.Encode()
	put, err := http.NewRequestWithContext(ctx, http.MethodPut, loc.String(), bytes.NewReader(b.Data))
	if err != nil {
		return err
	}
	put.Header.Set("Content-Type", "application/octet-stream")
	if _, err := r.do(put, http.StatusCreated); err != nil {
		return fmt.Errorf("oci: upload %s: %w", b.Digest, err)
	}
	return nil
}

func (r *Registry) do(req *http.Request, want int) (*http.Response, error) {
	c := r.Client
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != want {
		return resp, fmt.Errorf("%s %s: %s: %s", req.Method, req.URL.Path, resp.Status, strings.TrimSpace(string(body)))
	}
	return resp, nil
}
