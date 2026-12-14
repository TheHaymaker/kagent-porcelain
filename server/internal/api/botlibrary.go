package api

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	wb "github.com/thehaymaker/kagent-porcelain/server/gen/workbench/v1"
	"github.com/thehaymaker/kagent-porcelain/server/internal/botlib"
	"github.com/thehaymaker/kagent-porcelain/server/internal/identity"
	"github.com/thehaymaker/kagent-porcelain/server/internal/library"
	"github.com/thehaymaker/kagent-porcelain/server/internal/store"
)

// botLibErr maps the bot library's errors, then the bot service's and the
// Library's.
func botLibErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, botlib.ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, botlib.ErrPermission):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, botlib.ErrNotAllowed):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, library.ErrInvalid), errors.Is(err, library.ErrPermission), errors.Is(err, library.ErrNotAllowed):
		return libStatus(err)
	}
	return botErr(err)
}

func (s *Server) botLibrary(ctx context.Context) (*botlib.Service, identity.Caller, error) {
	_, c, err := s.botPerson(ctx)
	if err != nil {
		return nil, c, err
	}
	if s.BotLibrary == nil {
		return nil, c, status.Error(codes.Unimplemented, "the bot library is not configured on this server")
	}
	return s.BotLibrary, c, nil
}

var botLibraryModes = map[string]wb.BotLibraryMode{
	store.BotLibraryUse: wb.BotLibraryMode_BOT_LIBRARY_MODE_USE, store.BotLibraryCopy: wb.BotLibraryMode_BOT_LIBRARY_MODE_COPY,
}

func scopeOut(scope string) wb.LibraryScope {
	for k, v := range libraryScopes {
		if string(v) == scope {
			return k
		}
	}
	return wb.LibraryScope_LIBRARY_SCOPE_UNSPECIFIED
}

func originOut(o botlib.Origin) *wb.BotLibraryOrigin {
	out := &wb.BotLibraryOrigin{EntryId: o.Use.EntryID, EntryName: o.Entry.Name, Mode: botLibraryModes[o.Use.Mode], VersionId: o.Use.VersionID,
		Semver: o.Version.Semver, Pinned: o.Use.PinnedVersionID != "", Scope: scopeOut(o.Entry.Scope)}
	if o.Latest != nil {
		out.LatestVersionId, out.LatestSemver = o.Latest.ID, o.Latest.Semver
	}
	return out
}

// PublishBot implements BotService (P1.26).
func (s *Server) PublishBot(ctx context.Context, req *wb.PublishBotRequest) (*wb.PublishBotResponse, error) {
	bl, c, err := s.botLibrary(ctx)
	if err != nil {
		return nil, err
	}
	scope, ok := libraryScopes[req.GetScope()]
	if !ok {
		return nil, status.Error(codes.InvalidArgument, "say where to publish the bot: its crew or the organisation")
	}
	v, a, err := bl.Publish(ctx, c, req.GetBotId(), req.GetSemver(), scope, req.GetDescription(), req.GetNote())
	if err != nil {
		return nil, botLibErr(err)
	}
	return &wb.PublishBotResponse{EntryId: v.EntryID, VersionId: v.ID, Semver: v.Semver, Status: libraryStatuses[v.Status], ApprovalId: a.ID}, nil
}

// UseLibraryBot implements BotService (P1.26).
func (s *Server) UseLibraryBot(ctx context.Context, req *wb.UseLibraryBotRequest) (*wb.UseLibraryBotResponse, error) {
	bl, c, err := s.botLibrary(ctx)
	if err != nil {
		return nil, err
	}
	used, err := bl.Use(ctx, c, botlib.UseInput{CrewID: req.GetCrewId(), EntryID: req.GetEntryId(), VersionID: req.GetVersionId(), Copy: req.GetCopy()})
	if err != nil {
		return nil, botLibErr(err)
	}
	o, err := bl.OriginOf(ctx, c, used.Bot.ID)
	if err != nil {
		return nil, botLibErr(err)
	}
	return &wb.UseLibraryBotResponse{Bot: s.botsOut(ctx, []store.Bot{used.Bot})[0], Origin: originOut(o), Dropped: used.Dropped}, nil
}

// PinLibraryBot implements BotService (P1.26).
func (s *Server) PinLibraryBot(ctx context.Context, req *wb.PinLibraryBotRequest) (*wb.PinLibraryBotResponse, error) {
	bl, c, err := s.botLibrary(ctx)
	if err != nil {
		return nil, err
	}
	b, _, err := bl.Pin(ctx, c, req.GetBotId(), req.GetVersionId())
	if err != nil {
		return nil, botLibErr(err)
	}
	o, err := bl.OriginOf(ctx, c, b.ID)
	if err != nil {
		return nil, botLibErr(err)
	}
	return &wb.PinLibraryBotResponse{Bot: s.botsOut(ctx, []store.Bot{b})[0], Origin: originOut(o)}, nil
}

// GetBotLibraryOrigin implements BotService (P1.26).
func (s *Server) GetBotLibraryOrigin(ctx context.Context, req *wb.GetBotLibraryOriginRequest) (*wb.GetBotLibraryOriginResponse, error) {
	bl, c, err := s.botLibrary(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := s.Bots.Get(ctx, req.GetBotId()); err != nil {
		return nil, botErr(err)
	}
	o, err := bl.OriginOf(ctx, c, req.GetBotId())
	if errors.Is(err, store.ErrNotFound) && o.Use.BotID == "" {
		return &wb.GetBotLibraryOriginResponse{}, nil
	}
	if err != nil {
		return nil, botLibErr(err)
	}
	return &wb.GetBotLibraryOriginResponse{Origin: originOut(o)}, nil
}

// ListLibraryBotVersions implements BotService (P1.26).
func (s *Server) ListLibraryBotVersions(ctx context.Context, req *wb.ListLibraryBotVersionsRequest) (*wb.ListLibraryBotVersionsResponse, error) {
	bl, c, err := s.botLibrary(ctx)
	if err != nil {
		return nil, err
	}
	vs, err := bl.Versions(ctx, c, req.GetEntryId())
	if err != nil {
		return nil, botLibErr(err)
	}
	out := &wb.ListLibraryBotVersionsResponse{}
	for _, v := range vs {
		out.Versions = append(out.Versions, &wb.LibraryBotVersion{VersionId: v.Version.ID, Semver: v.Version.Semver,
			Status: libraryStatuses[v.Version.Status], PublishedAt: tsPtr(v.Version.PublishedAt), Changes: v.Changes})
	}
	return out, nil
}
