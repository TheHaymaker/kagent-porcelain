// Package images makes images for the platform Designer through the model
// gateway, and keeps them for the conversation's requester (plan P0.14).
//
// The gateway holds the cap: only its image-spend team's key may call the
// image model, and an image that would take the team past its monthly budget
// ($20) is refused with budget_exceeded before Vertex AI is called
// (agents/model-gateway/workbench_images.py). The server holds that one key,
// makes one image at a time, and stores each image in its own database, so
// the chat loads it behind sign-in and no image has a public URL.
package images

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// MaxBytes bounds one image, as the database does.
const MaxBytes = 8 << 20

// MaxPromptRunes bounds what the Designer may ask for in one image.
const MaxPromptRunes = 2000

var (
	// ErrBudgetSpent means the month's image budget is spent.
	ErrBudgetSpent = errors.New("this month's image budget is spent, so no more images can be made until it resets")
	// ErrRefused means the gateway refused the call for another reason (the
	// key is not under the team, or the model is not served).
	ErrRefused = errors.New("the model gateway refused to make an image")
)

// Image is one image the gateway made.
type Image struct {
	Data        []byte
	ContentType string
}

// Gateway calls the model gateway's OpenAI-compatible images API.
type Gateway struct {
	// BaseURL is the API root, e.g. http://model-gateway:4000/v1.
	BaseURL string
	// APIKey is the Designer's key, under the image-spend team.
	APIKey string
	Model  string
	HTTP   *http.Client
}

// Make asks for one image. tag is passed to the gateway for its spend logs.
func (g *Gateway) Make(ctx context.Context, prompt, tag string) (Image, error) {
	body, err := json.Marshal(map[string]any{"model": g.Model, "prompt": prompt, "n": 1, "tags": []string{tag}})
	if err != nil {
		return Image{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(g.BaseURL, "/")+"/images/generations", bytes.NewReader(body))
	if err != nil {
		return Image{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if g.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+g.APIKey)
	}
	hc := g.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 3 * time.Minute}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return Image{}, fmt.Errorf("calling the model gateway: %w", err)
	}
	defer resp.Body.Close()
	// Base64 makes the answer about 4/3 the image's size.
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxBytes*4/3+64<<10))
	if err != nil {
		return Image{}, fmt.Errorf("reading the model gateway's answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		if strings.Contains(string(raw), "budget_exceeded") || strings.Contains(strings.ToLower(string(raw)), "budget has been exceeded") {
			return Image{}, ErrBudgetSpent
		}
		if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusUnauthorized {
			return Image{}, ErrRefused
		}
		return Image{}, fmt.Errorf("the model gateway answered HTTP %d", resp.StatusCode)
	}
	var out struct {
		Data []struct {
			B64 string `json:"b64_json"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Image{}, fmt.Errorf("reading the model gateway's answer: %w", err)
	}
	// Only inline bytes are accepted: a URL answer would point somewhere
	// outside Workbench.
	if len(out.Data) != 1 || out.Data[0].B64 == "" {
		return Image{}, errors.New("the model gateway answered without an image")
	}
	data, err := base64.StdEncoding.DecodeString(out.Data[0].B64)
	if err != nil {
		return Image{}, fmt.Errorf("the image is not valid base64: %w", err)
	}
	if len(data) > MaxBytes {
		return Image{}, fmt.Errorf("the image is larger than %d bytes", MaxBytes)
	}
	ct := http.DetectContentType(data)
	switch ct {
	case "image/png", "image/jpeg", "image/webp":
	default:
		return Image{}, fmt.Errorf("the model gateway answered with %s, not an image", ct)
	}
	return Image{Data: data, ContentType: ct}, nil
}

// Maker makes one image from a prompt; Gateway implements it.
type Maker interface {
	Make(ctx context.Context, prompt, tag string) (Image, error)
}

// Store keeps images; *store.Store implements it.
type Store interface {
	SaveGeneratedImage(ctx context.Context, img store.GeneratedImage) (store.GeneratedImage, error)
	GetGeneratedImage(ctx context.Context, id string) (store.GeneratedImage, error)
}

// Service makes and keeps images.
type Service struct {
	Store Store
	Maker Maker
	Model string
	// PriceMicros is one image's price, recorded with the image.
	PriceMicros int64
	// Agents are the session agents (namespace/name) whose conversations
	// may make images: the platform Designer, and the Concierge it runs
	// inside as a subagent. Empty means none.
	Agents []string
	// mu makes one image at a time, so two calls never race the cap.
	mu sync.Mutex
}

// Request is one image to make.
type Request struct {
	SessionID   string
	RequesterID string
	Agent       string
	Prompt      string
}

// AgentAllowed reports whether a session's agent may make images.
func (s *Service) AgentAllowed(agent string) bool {
	for _, a := range s.Agents {
		if a != "" && a == agent {
			return true
		}
	}
	return false
}

// Make makes and stores one image.
func (s *Service) Make(ctx context.Context, r Request) (store.GeneratedImage, error) {
	prompt := strings.TrimSpace(r.Prompt)
	switch {
	case prompt == "":
		return store.GeneratedImage{}, errors.New("describe the image to make")
	case utf8.RuneCountInString(prompt) > MaxPromptRunes:
		return store.GeneratedImage{}, fmt.Errorf("describe the image in at most %d characters", MaxPromptRunes)
	case r.SessionID == "" || r.RequesterID == "":
		return store.GeneratedImage{}, errors.New("images are made in a conversation")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	img, err := s.Maker.Make(ctx, prompt, "session:"+r.SessionID)
	if err != nil {
		return store.GeneratedImage{}, err
	}
	return s.Store.SaveGeneratedImage(ctx, store.GeneratedImage{SessionID: r.SessionID, RequesterID: r.RequesterID,
		Agent: r.Agent, Model: s.Model, Prompt: prompt, ContentType: img.ContentType, Data: img.Data, CostMicros: s.PriceMicros})
}

// Get returns an image for the person it was made for. Anyone else gets
// store.ErrNotFound, so the answer says nothing about other people's images.
func (s *Service) Get(ctx context.Context, personID, id string) (store.GeneratedImage, error) {
	img, err := s.Store.GetGeneratedImage(ctx, id)
	if err != nil {
		return img, err
	}
	if personID == "" || img.RequesterID != personID {
		return store.GeneratedImage{}, store.ErrNotFound
	}
	return img, nil
}
