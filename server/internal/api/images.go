package api

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// GetImage implements ImageService (plan P0.14): an image the Designer made,
// for the person the conversation is for. For anyone else, and for an ID
// that does not exist, it is NotFound, so the answer says nothing about
// other people's images.
func (s *Server) GetImage(ctx context.Context, req *wb.GetImageRequest) (*wb.GetImageResponse, error) {
	c, err := s.caller(ctx)
	if err != nil {
		return nil, err
	}
	if req.GetImageId() == "" {
		return nil, status.Error(codes.InvalidArgument, "image_id is required")
	}
	if s.Images == nil {
		return nil, status.Error(codes.Unavailable, "images are not set up on this Workbench")
	}
	img, err := s.Images.Get(ctx, c.ID, req.GetImageId())
	if errors.Is(err, store.ErrNotFound) {
		return nil, status.Error(codes.NotFound, "not found")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, "could not read the image")
	}
	return &wb.GetImageResponse{ImageId: img.ID, ContentType: img.ContentType, Data: img.Data, Prompt: img.Prompt,
		CreatedAt: timestamppb.New(img.CreatedAt)}, nil
}
