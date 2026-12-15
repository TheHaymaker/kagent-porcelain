package api

import (
	"bytes"
	"context"
	"testing"

	"github.com/kagent-dev/kagent/go/core/pkg/auth"
	"google.golang.org/grpc/codes"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/images"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

func TestImagesOverAPI(t *testing.T) {
	srv, s, as := newServer(t)
	ctx := context.Background()
	if p := MethodPolicies(); p["/workbench.v1.ImageService/GetImage"] != auth.AccessRead {
		t.Fatal("GetImage needs a read policy")
	}
	*as = identity.Caller{ID: "maya", Groups: []string{"requesters"}}
	if _, err := srv.GetImage(ctx, &wb.GetImageRequest{ImageId: "img_1"}); code(err) != codes.Unavailable {
		t.Fatalf("no images set up: %v", err)
	}
	srv.Images = &images.Service{Store: s}
	data := []byte("\x89PNG\r\n\x1a\nbytes")
	img, err := s.SaveGeneratedImage(ctx, store.GeneratedImage{SessionID: "ctx1", RequesterID: "maya", Agent: "kagent/workbench-concierge",
		Model: "gemini-nano-banana-3", Prompt: "a logo", ContentType: "image/png", Data: data, CostMicros: 34000})
	if err != nil {
		t.Fatal(err)
	}
	got, err := srv.GetImage(ctx, &wb.GetImageRequest{ImageId: img.ID})
	if err != nil || !bytes.Equal(got.Data, data) || got.ContentType != "image/png" || got.Prompt != "a logo" || got.CreatedAt == nil {
		t.Fatalf("requester: %v %+v", err, got)
	}
	if _, err := srv.GetImage(ctx, &wb.GetImageRequest{}); code(err) != codes.InvalidArgument {
		t.Fatalf("no id: %v", err)
	}
	// Someone else, even a platform engineer, sees the same as for an image
	// that does not exist.
	*as = identity.Caller{ID: "sam", Groups: []string{"platform-engineers"}}
	for _, id := range []string{img.ID, "img_missing"} {
		if _, err := srv.GetImage(ctx, &wb.GetImageRequest{ImageId: id}); code(err) != codes.NotFound {
			t.Fatalf("%s: %v", id, err)
		}
	}
	// The database keeps only pictures of a bounded size.
	if _, err := s.SaveGeneratedImage(ctx, store.GeneratedImage{SessionID: "ctx1", RequesterID: "maya", ContentType: "text/html", Data: data}); err == nil {
		t.Fatal("stored text/html")
	}
	if _, err := s.SaveGeneratedImage(ctx, store.GeneratedImage{SessionID: "ctx1", RequesterID: "maya", ContentType: "image/png"}); err == nil {
		t.Fatal("stored an empty image")
	}
}
