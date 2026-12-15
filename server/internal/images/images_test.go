package images

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func pngBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.RGBA{R: 200, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// gateway answers like the model gateway, recording what it was asked.
func gateway(t *testing.T, status int, body string) (*Gateway, *map[string]any) {
	t.Helper()
	got := map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" || r.Header.Get("Authorization") != "Bearer sk-images" {
			http.Error(w, "wrong call", http.StatusTeapot)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &Gateway{BaseURL: srv.URL + "/v1/", APIKey: "sk-images", Model: "gemini-nano-banana-3"}, &got
}

func TestGatewayMakesOneImage(t *testing.T) {
	data := pngBytes(t)
	g, got := gateway(t, 200, `{"data":[{"b64_json":"`+base64.StdEncoding.EncodeToString(data)+`"}]}`)
	img, err := g.Make(context.Background(), "a blue form", "session:s1")
	if err != nil || img.ContentType != "image/png" || !bytes.Equal(img.Data, data) {
		t.Fatalf("image %q %v", img.ContentType, err)
	}
	if (*got)["model"] != "gemini-nano-banana-3" || (*got)["n"] != float64(1) || (*got)["prompt"] != "a blue form" {
		t.Fatalf("asked %v", *got)
	}
}

func TestGatewayRefusals(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"cap reached", 400, `{"error":{"message":"budget_exceeded: this month's image budget is spent","type":"budget_exceeded"}}`, ErrBudgetSpent},
		{"team budget", 400, `{"error":{"message":"Budget has been exceeded! Team=image-spend"}}`, ErrBudgetSpent},
		{"not the image team", 403, `{"error":"only the image-spend team may make images"}`, ErrRefused},
		{"bad key", 401, `{}`, ErrRefused},
	} {
		g, _ := gateway(t, c.status, c.body)
		if _, err := g.Make(context.Background(), "x", "t"); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	// A link to an image somewhere else, or bytes that are not an image,
	// are not shown.
	for _, body := range []string{`{"data":[{"url":"https://example.com/a.png"}]}`, `{"data":[]}`,
		`{"data":[{"b64_json":"` + base64.StdEncoding.EncodeToString([]byte("<script>alert(1)</script>")) + `"}]}`} {
		g, _ := gateway(t, 200, body)
		if _, err := g.Make(context.Background(), "x", "t"); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}

type memStore struct {
	mu   sync.Mutex
	imgs map[string]store.GeneratedImage
}

func (m *memStore) SaveGeneratedImage(_ context.Context, img store.GeneratedImage) (store.GeneratedImage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	img.ID = store.NewID("img")
	m.imgs[img.ID] = img
	return img, nil
}

func (m *memStore) GetGeneratedImage(_ context.Context, id string) (store.GeneratedImage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if img, ok := m.imgs[id]; ok {
		return img, nil
	}
	return store.GeneratedImage{}, store.ErrNotFound
}

type fakeMaker struct {
	calls int
	err   error
	tag   string
}

func (f *fakeMaker) Make(_ context.Context, _, tag string) (Image, error) {
	f.calls++
	f.tag = tag
	if f.err != nil {
		return Image{}, f.err
	}
	return Image{Data: []byte("png"), ContentType: "image/png"}, nil
}

func TestServiceMakesAndKeepsForTheRequester(t *testing.T) {
	ctx := context.Background()
	m := &fakeMaker{}
	s := &Service{Store: &memStore{imgs: map[string]store.GeneratedImage{}}, Maker: m, Model: "gemini-nano-banana-3", PriceMicros: 34000,
		Agents: []string{"kagent/workbench-designer"}}
	if s.AgentAllowed("kagent/wb-builder") || s.AgentAllowed("") || !s.AgentAllowed("kagent/workbench-designer") {
		t.Fatal("agents")
	}
	for _, r := range []Request{{SessionID: "s1", RequesterID: "maya", Prompt: "  "}, {SessionID: "s1", RequesterID: "maya",
		Prompt: strings.Repeat("a", MaxPromptRunes+1)}, {RequesterID: "maya", Prompt: "x"}} {
		if _, err := s.Make(ctx, r); err == nil {
			t.Errorf("made %+v", r)
		}
	}
	if m.calls != 0 {
		t.Fatal("asked the gateway for a refused image")
	}
	img, err := s.Make(ctx, Request{SessionID: "s1", RequesterID: "maya", Agent: "kagent/workbench-designer", Prompt: " a logo "})
	if err != nil || img.Prompt != "a logo" || img.CostMicros != 34000 || m.tag != "session:s1" {
		t.Fatalf("%+v %v", img, err)
	}
	if got, err := s.Get(ctx, "maya", img.ID); err != nil || got.ID != img.ID {
		t.Fatalf("requester: %v", err)
	}
	for _, who := range []string{"sam", ""} {
		if _, err := s.Get(ctx, who, img.ID); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%q saw maya's image: %v", who, err)
		}
	}
	m.err = ErrBudgetSpent
	if _, err := s.Make(ctx, Request{SessionID: "s1", RequesterID: "maya", Prompt: "another"}); !errors.Is(err, ErrBudgetSpent) {
		t.Fatalf("spent: %v", err)
	}
}
