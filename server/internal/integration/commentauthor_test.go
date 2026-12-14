package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// CommentAuthor asks GitLab who wrote a merge request comment in the
// integration's own project, and that user's public email (review N1).
func TestGitLabCommentAuthor(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.EscapedPath())
		if r.Header.Get("PRIVATE-TOKEN") != "tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.EscapedPath() {
		case "/api/v4/projects/platform%2Fapi/merge_requests/3/notes/55":
			_ = json.NewEncoder(w).Encode(map[string]any{"author": map[string]any{"id": 9, "username": "dana"}})
		case "/api/v4/projects/platform%2Fapi/merge_requests/3/notes/56":
			_ = json.NewEncoder(w).Encode(map[string]any{"author": map[string]any{}})
		case "/api/v4/users/9":
			_ = json.NewEncoder(w).Encode(map[string]any{"username": "dana", "public_email": " dana@example.com "})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	g := GitLab{BaseURL: srv.URL, Token: "tok", HTTP: srv.Client()}
	ctx := context.Background()
	a, err := g.CommentAuthor(ctx, "platform/api", "3", "55")
	if err != nil || a.Username != "dana" || a.PublicEmail != "dana@example.com" {
		t.Fatalf("%+v %v", a, err)
	}
	if len(paths) != 2 {
		t.Fatalf("calls %v", paths)
	}
	if _, err := g.CommentAuthor(ctx, "platform/api", "3", "56"); err == nil {
		t.Fatal("a note with no author must fail")
	}
	if _, err := g.CommentAuthor(ctx, "platform/api", "3", "57"); err == nil {
		t.Fatal("an unknown note must fail")
	}
	before := len(paths)
	for _, bad := range [][2]string{{"3", ""}, {"", "55"}, {"3/../4", "55"}, {"3", "55?x=1"}} {
		if _, err := g.CommentAuthor(ctx, "platform/api", bad[0], bad[1]); err == nil {
			t.Errorf("%q: must be refused", bad)
		}
	}
	if len(paths) != before {
		t.Fatalf("bad ids reached GitLab: %v", paths[before:])
	}
}
