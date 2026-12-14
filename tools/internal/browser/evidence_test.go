package browser

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestEvidencePutIsCreateOnly(t *testing.T) {
	var mu sync.Mutex
	stored := map[string][]byte{}
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodPost || r.URL.Path != "/upload/storage/v1/b/proj-workbench-evidence/o" ||
			q.Get("uploadType") != "media" || q.Get("ifGenerationMatch") != "0" || r.Header.Get("Content-Type") != "image/png" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if _, ok := stored[q.Get("name")]; ok {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		stored[q.Get("name")] = b
	}))
	defer srv.Close()
	e := &Evidence{Bucket: "proj-workbench-evidence", HTTP: srv.Client(), BaseURL: srv.URL}
	png := []byte("\x89PNG fake")
	sum := sha256.Sum256(png)
	for range 2 { // the second is a 412: already there, which is fine
		if err := e.Put(context.Background(), sum[:], png); err != nil {
			t.Fatal(err)
		}
	}
	obj := EvidenceObject(sum[:])
	if !strings.HasPrefix(obj, "screenshots/") || !strings.HasSuffix(obj, ".png") || !bytes.Equal(stored[obj], png) || len(stored) != 1 {
		t.Fatalf("stored %v", stored)
	}
	fail = true
	if err := e.Put(context.Background(), sum[:], png); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("a refused upload must say so: %v", err)
	}
}
