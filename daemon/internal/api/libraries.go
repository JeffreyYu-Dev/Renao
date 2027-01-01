package api

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"daemon/internal/api/daemonv1"
	"daemon/internal/cloud"
	"daemon/internal/folders"
	"daemon/internal/session"
)

// Libraries is what the API needs to know which libraries there are.
type Libraries interface {
	Libraries(ctx context.Context) ([]cloud.Library, error)
	Storage(ctx context.Context) (used, limit int64, err error)
}

type libraryService struct {
	daemonv1.UnimplementedLibraryServiceServer
	libraries Libraries
	folders   Folders
}

func (s *libraryService) ListLibraries(ctx context.Context, _ *daemonv1.ListLibrariesRequest) (*daemonv1.ListLibrariesResponse, error) {
	list, err := s.list(ctx)
	if err != nil {
		return nil, err
	}
	here := map[string]string{}
	for _, folder := range s.folders.Current().Folders {
		here[folder.Library] = folder.Path
	}
	resp := &daemonv1.ListLibrariesResponse{}
	for _, library := range list {
		resp.Libraries = append(resp.Libraries, &daemonv1.Library{Id: library.ID, Name: library.Name, Folder: here[library.ID]})
	}
	return resp, nil
}

func (s *libraryService) ConnectLibrary(ctx context.Context, req *daemonv1.ConnectLibraryRequest) (*daemonv1.ConnectLibraryResponse, error) {
	list, err := s.list(ctx)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(list, func(library cloud.Library) bool { return library.ID == req.GetLibraryId() })
	if at < 0 {
		return &daemonv1.ConnectLibraryResponse{Problem: daemonv1.ConnectProblem_CONNECT_PROBLEM_NOT_FOUND}, nil
	}
	folder, err := s.folders.Connect(list[at].ID, list[at].Name, req.GetFolder(), req.GetInstead())
	return connected(folder, err)
}

// connected splits what the caller should know from every other error.
func connected(folder string, err error) (*daemonv1.ConnectLibraryResponse, error) {
	var (
		cantOpen *folders.CantOpenError
		overlap  *folders.OverlapError
		already  *folders.AlreadyHereError
	)
	switch {
	case err == nil:
		return &daemonv1.ConnectLibraryResponse{Folder: folder}, nil
	case errors.Is(err, folders.ErrNobody):
		return nil, errSignedOut
	case errors.As(err, &cantOpen):
		slog.Warn("can't open a folder", "err", err)
		return &daemonv1.ConnectLibraryResponse{
			Problem: daemonv1.ConnectProblem_CONNECT_PROBLEM_CANT_OPEN, Folder: cantOpen.Path,
		}, nil
	case errors.As(err, &overlap):
		return &daemonv1.ConnectLibraryResponse{
			Problem: daemonv1.ConnectProblem_CONNECT_PROBLEM_OVERLAPS, Folder: overlap.Path, OtherFolder: overlap.Other,
		}, nil
	case errors.As(err, &already):
		return &daemonv1.ConnectLibraryResponse{
			Problem: daemonv1.ConnectProblem_CONNECT_PROBLEM_ALREADY_HERE, OtherFolder: already.Folder,
		}, nil
	case errors.Is(err, folders.ErrNeedsFolder):
		return &daemonv1.ConnectLibraryResponse{Problem: daemonv1.ConnectProblem_CONNECT_PROBLEM_NEEDS_FOLDER}, nil
	default:
		return nil, err
	}
}

var errSignedOut = status.Error(codes.Unauthenticated, "not signed in")

// list asks the server, and turns its errors into what the caller should know.
func (s *libraryService) list(ctx context.Context) ([]cloud.Library, error) {
	list, err := s.libraries.Libraries(ctx)
	return list, reached("list the libraries", err)
}

func (s *libraryService) GetStorage(ctx context.Context, _ *daemonv1.GetStorageRequest) (*daemonv1.GetStorageResponse, error) {
	used, limit, err := s.libraries.Storage(ctx)
	if err != nil {
		return nil, reached("see how much is stored", err)
	}
	return &daemonv1.GetStorageResponse{UsedBytes: used, LimitBytes: limit}, nil
}

// reached turns an error from the server into one for the caller. what is what it was asked for.
func reached(what string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, session.ErrSignedOut), errors.Is(err, cloud.ErrSignedOut):
		return errSignedOut
	}
	slog.Warn("can't "+what, "err", err)
	// Not Unavailable, which means that the daemon isn't running.
	return status.Error(codes.FailedPrecondition, "can't reach the server")
}
