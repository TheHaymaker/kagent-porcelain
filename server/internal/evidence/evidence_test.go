package evidence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func refOf(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}

func TestGCSGet(t *testing.T) {
	png := []byte("\x89PNG fake")
	ref := refOf(png)
	objects := map[string][]byte{
		"/storage/v1/b/wb-evidence/o/screenshots%2F" + ref[7:] + ".png": png,
	}
	tampered := refOf([]byte("other"))
	objects["/storage/v1/b/wb-evidence/o/screenshots%2F"+tampered[7:]+".png"] = png
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("alt") != "media" {
			http.Error(w, "want alt=media", http.StatusBadRequest)
			return
		}
		b, ok := objects[r.URL.EscapedPath()]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	defer srv.Close()
	g := &GCS{Bucket: "wb-evidence", BaseURL: srv.URL, HTTP: srv.Client()}
	ctx := context.Background()

	data, ct, err := g.Get(ctx, ref)
	if err != nil || string(data) != string(png) || ct != "image/png" {
		t.Fatalf("get: %q %q %v", data, ct, err)
	}
	if _, _, err := g.Get(ctx, refOf([]byte("missing"))); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, _, err := g.Get(ctx, tampered); err == nil {
		t.Fatal("bytes that do not hash to the ref must be refused")
	}
	for _, bad := range []string{"", "sha256:abc", "sha256:" + string(make([]byte, 64)), "md5:" + ref[7:], "SHA256:" + ref[7:]} {
		if _, _, err := g.Get(ctx, bad); err == nil || errors.Is(err, ErrNotFound) {
			t.Errorf("ref %q must be refused before any read: %v", bad, err)
		}
	}
}

func TestCites(t *testing.T) {
	ref := refOf([]byte("x"))
	ev := map[string]any{"url": "https://wb-preview-a.run.app", "steps": []any{map[string]any{"evidence": []any{ref}}},
		"evidence": []any{map[string]any{"ref": ref, "kind": "screenshot"}}}
	if !Cites(ev, ref) || !Cites([]string{ref}, ref) {
		t.Fatal("nested refs are cited")
	}
	if Cites(ev, refOf([]byte("y"))) || Cites(map[string]any{"note": "see " + ref}, ref) {
		t.Fatal("only whole string values cite a ref")
	}
}
