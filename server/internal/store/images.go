package store

import (
	"context"
	"time"
)

// GeneratedImage is an image the platform Designer made (plan P0.14).
type GeneratedImage struct {
	ID          string
	SessionID   string
	RequesterID string
	Agent       string
	Model       string
	Prompt      string
	ContentType string
	Data        []byte
	CostMicros  int64
	CreatedAt   time.Time
}

// SaveGeneratedImage stores an image and returns it with its ID and time.
func (s *Store) SaveGeneratedImage(ctx context.Context, img GeneratedImage) (GeneratedImage, error) {
	if img.ID == "" {
		img.ID = NewID("img")
	}
	err := s.pool.QueryRow(ctx, `
		INSERT INTO generated_image (id, session_id, requester_id, agent, model, prompt, content_type, data, cost_micros)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING created_at`,
		img.ID, img.SessionID, img.RequesterID, img.Agent, img.Model, img.Prompt, img.ContentType, img.Data, img.CostMicros).
		Scan(&img.CreatedAt)
	return img, mapErr(err)
}

// GetGeneratedImage returns an image by ID.
func (s *Store) GetGeneratedImage(ctx context.Context, id string) (GeneratedImage, error) {
	var img GeneratedImage
	err := s.pool.QueryRow(ctx, `
		SELECT id, session_id, requester_id, agent, model, prompt, content_type, data, cost_micros, created_at
		FROM generated_image WHERE id = $1`, id).
		Scan(&img.ID, &img.SessionID, &img.RequesterID, &img.Agent, &img.Model, &img.Prompt, &img.ContentType, &img.Data,
			&img.CostMicros, &img.CreatedAt)
	return img, mapErr(err)
}
