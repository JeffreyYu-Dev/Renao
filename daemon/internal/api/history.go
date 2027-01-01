package api

import (
	"context"
	"errors"
	"log/slog"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"daemon/internal/api/daemonv1"
	"daemon/internal/syncengine"
)

// History is what the API needs to show what files were, and to bring that back.
type History interface {
	History(ctx context.Context, path string, each func([]syncengine.FileVersion) error) error
	DeletedFiles(ctx context.Context, each func(folder string, files []syncengine.DeletedFile) error) error
	Restore(ctx context.Context, path string, number int) (newest int, err error)
	Edits(ctx context.Context, path string) ([]syncengine.FileVersion, error)
	Open(ctx context.Context, path string, number int) (file string, err error)
	Label(ctx context.Context, path string, number int, title, tag *string) error
}

type historyService struct {
	daemonv1.UnimplementedHistoryServiceServer
	history History
}

// whyNot has what somebody can do something about. The texts are for them.
var whyNot = map[error]codes.Code{
	syncengine.ErrNoFile:       codes.NotFound,
	syncengine.ErrNoVersion:    codes.NotFound,
	syncengine.ErrStillHere:    codes.InvalidArgument,
	syncengine.ErrNotSent:      codes.FailedPrecondition,
	syncengine.ErrStillSyncing: codes.FailedPrecondition,
	syncengine.ErrTwoEdits:     codes.FailedPrecondition,
	syncengine.ErrNameTaken:    codes.AlreadyExists,
	syncengine.ErrBadName:      codes.InvalidArgument,
	syncengine.ErrCantRename:   codes.FailedPrecondition,
	syncengine.ErrBadLabel:     codes.InvalidArgument,
	syncengine.ErrNoSpace:      codes.ResourceExhausted,
	syncengine.ErrDamaged:      codes.DataLoss,
	syncengine.ErrNoDir:        codes.NotFound,
	syncengine.ErrAway:         codes.FailedPrecondition,
	syncengine.ErrNotAllowed:   codes.PermissionDenied,
}

func answerHistory(what string, err error) error {
	for known, code := range whyNot {
		if errors.Is(err, known) {
			return status.Error(code, known.Error())
		}
	}
	return answer(what, err)
}

func (s *historyService) ListVersions(req *daemonv1.ListVersionsRequest, stream grpc.ServerStreamingServer[daemonv1.ListVersionsResponse]) error {
	return answerHistory("list versions", s.history.History(stream.Context(), req.GetPath(), func(versions []syncengine.FileVersion) error {
		resp := &daemonv1.ListVersionsResponse{}
		for _, v := range versions {
			resp.Versions = append(resp.Versions, versionOf(v))
		}
		return stream.Send(resp)
	}))
}

func (s *historyService) ListDeleted(_ *daemonv1.ListDeletedRequest, stream grpc.ServerStreamingServer[daemonv1.ListDeletedResponse]) error {
	return answerHistory("list deleted files", s.history.DeletedFiles(stream.Context(), func(folder string, files []syncengine.DeletedFile) error {
		resp := &daemonv1.ListDeletedResponse{Folder: folder}
		for _, f := range files {
			resp.Files = append(resp.Files, &daemonv1.DeletedFile{Path: f.Path, Size: f.Size, DeletedAt: f.DeletedAt.Unix(), GoneAt: f.GoneAt.Unix()})
		}
		return stream.Send(resp)
	}))
}

func (s *historyService) Restore(ctx context.Context, req *daemonv1.RestoreRequest) (*daemonv1.RestoreResponse, error) {
	newest, err := s.history.Restore(ctx, req.GetPath(), int(req.GetVersion()))
	if err != nil {
		return nil, answerHistory("restore a file", err)
	}
	return &daemonv1.RestoreResponse{Version: int64(newest)}, nil
}

func versionOf(v syncengine.FileVersion) *daemonv1.FileVersion {
	return &daemonv1.FileVersion{
		Number:    int64(v.Number),
		Size:      v.Size,
		CreatedAt: v.CreatedAt.Unix(),
		Computer:  v.Device,
		Title:     v.Title,
		Tag:       v.Tag,
		Newest:    v.Newest,
		OtherEdit: v.Branch != "",
		Id:        v.ID,
		ParentId:  v.Parent,
		MergedId:  v.Merged,
		Here:      v.Here,
	}
}

func (s *historyService) ListEdits(ctx context.Context, req *daemonv1.ListEditsRequest) (*daemonv1.ListEditsResponse, error) {
	edits, err := s.history.Edits(ctx, req.GetPath())
	if err != nil {
		return nil, answerHistory("list edits", err)
	}
	resp := &daemonv1.ListEditsResponse{}
	for _, v := range edits {
		resp.Versions = append(resp.Versions, versionOf(v))
	}
	return resp, nil
}

func (s *historyService) OpenVersion(ctx context.Context, req *daemonv1.OpenVersionRequest) (*daemonv1.OpenVersionResponse, error) {
	file, err := s.history.Open(ctx, req.GetPath(), int(req.GetVersion()))
	if errors.Is(err, syncengine.ErrDamaged) {
		slog.Error("can't open a version", "err", err)
	}
	if err != nil {
		return nil, answerHistory("open a version", err)
	}
	return &daemonv1.OpenVersionResponse{File: file}, nil
}

func (s *historyService) NameVersion(ctx context.Context, req *daemonv1.NameVersionRequest) (*daemonv1.NameVersionResponse, error) {
	if req.Title == nil && req.Tag == nil {
		return nil, status.Error(codes.InvalidArgument, "give a title or a tag")
	}
	if err := s.history.Label(ctx, req.GetPath(), int(req.GetVersion()), req.Title, req.Tag); err != nil {
		return nil, answerHistory("name a version", err)
	}
	return &daemonv1.NameVersionResponse{}, nil
}
