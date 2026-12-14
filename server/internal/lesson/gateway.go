package lesson

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// Gateway talks to the model gateway's OpenAI-compatible API (LiteLLM):
// /embeddings for vectors and /chat/completions for the cheap model. It is
// deliberately thin; the gateway handles credentials, retries and spend.
type Gateway struct {
	// BaseURL is the API root, e.g. http://model-gateway:4000/v1.
	BaseURL string
	// APIKey is the gateway's virtual key for Workbench, if it needs one.
	APIKey         string
	EmbeddingModel string
	ChatModel      string
	Client         *http.Client
}

func (g *Gateway) post(ctx context.Context, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(g.BaseURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if g.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+g.APIKey)
	}
	client := g.Client
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("model gateway %s: %s: %s", path, resp.Status, strings.TrimSpace(string(b[:min(len(b), 300)])))
	}
	return json.Unmarshal(b, out)
}

// Embedder returns the gateway as an Embedder.
func (g *Gateway) Embedder() Embedder { return gatewayEmbedder{g} }

// Summarizer returns the gateway as a Summarizer.
func (g *Gateway) Summarizer() Summarizer { return gatewaySummarizer{g} }

type gatewayEmbedder struct{ g *Gateway }

func (e gatewayEmbedder) Model() string { return e.g.EmbeddingModel }

func (e gatewayEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	var out struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := e.g.post(ctx, "/embeddings", map[string]any{"model": e.g.EmbeddingModel, "input": texts}, &out); err != nil {
		return nil, err
	}
	vecs := make([][]float32, len(texts))
	for _, d := range out.Data {
		if d.Index >= 0 && d.Index < len(vecs) {
			vecs[d.Index] = d.Embedding
		}
	}
	return vecs, nil
}

type gatewaySummarizer struct{ g *Gateway }

func (s gatewaySummarizer) chat(ctx context.Context, system, user string) (string, error) {
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	err := s.g.post(ctx, "/chat/completions", map[string]any{"model": s.g.ChatModel, "temperature": 0,
		"messages": []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": user}}}, &out)
	if err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", errors.New("model gateway returned no choices")
	}
	return out.Choices[0].Message.Content, nil
}

const comparePrompt = `You consolidate short rules that coding agents learned from people's corrections.
Given two rules, decide whether they are duplicates (say the same thing), conflict (cannot both be followed), or are unrelated.
For duplicates, write one merged rule of at most two sentences that keeps every specific detail of both.
Answer with JSON only: {"relation": "duplicate" | "conflict" | "unrelated", "merged": "...", "reason": "one short sentence"}.`

func (s gatewaySummarizer) Compare(ctx context.Context, a, b string) (Verdict, error) {
	text, err := s.chat(ctx, comparePrompt, "Rule A: "+a+"\nRule B: "+b)
	if err != nil {
		return Verdict{}, err
	}
	return ParseVerdict(text)
}

// ParseVerdict reads the model's JSON answer, tolerating text around it.
func ParseVerdict(text string) (Verdict, error) {
	start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if start < 0 || end < start {
		return Verdict{}, fmt.Errorf("no JSON in model answer")
	}
	var v struct {
		Relation string `json:"relation"`
		Merged   string `json:"merged"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(text[start:end+1]), &v); err != nil {
		return Verdict{}, fmt.Errorf("model answer: %w", err)
	}
	r := Relation(strings.ToLower(strings.TrimSpace(v.Relation)))
	switch r {
	case Duplicate, Conflict, Unrelated:
	default:
		return Verdict{}, fmt.Errorf("model answer: unknown relation %q", v.Relation)
	}
	return Verdict{Relation: r, Merged: strings.TrimSpace(v.Merged), Reason: strings.TrimSpace(v.Reason)}, nil
}

const draftPrompt = `You write Agent Skills (SKILL.md files) for coding agents that build small internal apps.
Turn the rule below, which agents kept being corrected on, into a short skill body in Markdown:
a one-paragraph explanation of when it applies, then numbered steps, then one short example.
Write only the body: no front matter, no title. At most 300 words.`

func (s gatewaySummarizer) DraftSkill(ctx context.Context, l store.Lesson) (string, error) {
	return s.chat(ctx, draftPrompt, l.Text)
}

// HashEmbedder is a deterministic, offline embedder: words hashed into a
// fixed number of buckets. Similar wording gives similar vectors, which is
// enough for tests and for development without a model gateway.
type HashEmbedder struct{ Dims int }

// Model implements Embedder.
func (h HashEmbedder) Model() string { return fmt.Sprintf("hash-%d", h.dims()) }

func (h HashEmbedder) dims() int {
	if h.Dims <= 0 {
		return 64
	}
	return h.Dims
}

// Embed implements Embedder.
func (h HashEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		v := make([]float32, h.dims())
		for w := range words(t) {
			f := fnv.New32a()
			_, _ = f.Write([]byte(w))
			v[f.Sum32()%uint32(len(v))]++
		}
		var n float64
		for _, x := range v {
			n += float64(x) * float64(x)
		}
		if n > 0 {
			for j := range v {
				v[j] = float32(float64(v[j]) / math.Sqrt(n))
			}
		}
		out[i] = v
	}
	return out, nil
}
