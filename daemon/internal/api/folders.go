package api

import (
	"context"
	"errors"
	"log/slog"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"daemon/internal/api/daemonv1"
	"daemon/internal/folders"
)

// Folders is what the API needs to choose what syncs.
type Folders interface {
	Check(path string) error
	Set(paths []string) error
	Connect(library, name, path string, instead bool) (folder string, err error)
	Current() folders.Status
	Watch(ctx context.Context) <-chan folders.Status
}

type folderService struct {
	daemonv1.UnimplementedFolderServiceServer
	folders Folders
}

func (s *folderService) CheckFolder(_ context.Context, req *daemonv1.CheckFolderRequest) (*daemonv1.CheckFolderResponse, error) {
	folder, err := cantOpen(s.folders.Check(req.GetPath()))
	if err != nil {
		return nil, err
	}
	return &daemonv1.CheckFolderResponse{CanOpen: folder == nil}, nil
}

func (s *folderService) SetFolders(_ context.Context, req *daemonv1.SetFoldersRequest) (*daemonv1.SetFoldersResponse, error) {
	folder, err := cantOpen(s.folders.Set(req.GetPaths()))
	if errors.Is(err, folders.ErrNobody) {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	if err != nil {
		return nil, err
	}
	if folder != nil {
		return &daemonv1.SetFoldersResponse{CantOpen: folder.Path}, nil
	}
	return &daemonv1.SetFoldersResponse{}, nil
}

func (s *folderService) WatchFolders(_ *daemonv1.WatchFoldersRequest, stream grpc.ServerStreamingServer[daemonv1.WatchFoldersResponse]) error {
	for current := range s.folders.Watch(stream.Context()) {
		if err := stream.Send(&daemonv1.WatchFoldersResponse{Paths: current.Paths(), Chosen: current.Chosen, UserId: &current.User}); err != nil {
			return err
		}
	}
	return nil
}

// cantOpen splits a folder that can't be opened, which the caller should know,
// from every other error.
func cantOpen(err error) (*folders.CantOpenError, error) {
	var folder *folders.CantOpenError
	if errors.As(err, &folder) {
		slog.Warn("can't open a folder", "err", err)
		return folder, nil
	}
	return nil, err
}
