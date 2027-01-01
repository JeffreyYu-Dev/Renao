package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"google.golang.org/grpc"

	"daemon/internal/api/daemonv1"
	"daemon/internal/syncengine"
)

// Files is what the API needs to show the files that are here, and to change them.
type Files interface {
	List(ctx context.Context, path string, each func([]syncengine.Entry) error) error
	Totals(ctx context.Context, path string) (syncengine.Totals, error)
	MakeFolder(ctx context.Context, in, name string) (string, error)
	Move(ctx context.Context, paths []string, to string) ([]syncengine.Result, error)
	Copy(ctx context.Context, paths []string, to string) ([]syncengine.Result, error)
	Delete(ctx context.Context, paths []string, forGood bool) ([]syncengine.Result, error)
}

type fileService struct {
	daemonv1.UnimplementedFileServiceServer
	files Files
}

var fileStates = map[syncengine.FileState]daemonv1.FileState{
	syncengine.Synced:     daemonv1.FileState_FILE_STATE_SYNCED,
	syncengine.ToUpload:   daemonv1.FileState_FILE_STATE_TO_UPLOAD,
	syncengine.ToDownload: daemonv1.FileState_FILE_STATE_TO_DOWNLOAD,
	syncengine.Waits:      daemonv1.FileState_FILE_STATE_WAITING,
	syncengine.TwoEdits:   daemonv1.FileState_FILE_STATE_TWO_EDITS,
}

var fileProblems = map[syncengine.FileProblem]daemonv1.FileProblem{
	syncengine.NotThere:         daemonv1.FileProblem_FILE_PROBLEM_NOT_THERE,
	syncengine.NotAllowed:       daemonv1.FileProblem_FILE_PROBLEM_NOT_ALLOWED,
	syncengine.IntoItself:       daemonv1.FileProblem_FILE_PROBLEM_INTO_ITSELF,
	syncengine.NoRoomHere:       daemonv1.FileProblem_FILE_PROBLEM_NO_ROOM,
	syncengine.NotSent:          daemonv1.FileProblem_FILE_PROBLEM_NOT_SENT,
	syncengine.ChangedMeanwhile: daemonv1.FileProblem_FILE_PROBLEM_CHANGED,
}

func (s *fileService) ListFolder(req *daemonv1.ListFolderRequest, stream grpc.ServerStreamingServer[daemonv1.ListFolderResponse]) error {
	return answerFiles("list a folder", s.files.List(stream.Context(), req.GetPath(), func(entries []syncengine.Entry) error {
		resp := &daemonv1.ListFolderResponse{}
		for _, e := range entries {
			one := &daemonv1.FolderEntry{Name: e.Name, Folder: e.Dir, Here: e.Here}
			if e.Dir {
				one.Size, one.ModifiedAt, one.Files = e.In.Size, seconds(e.In.ModifiedNS), int64(e.In.Files)
				one.ToUpload, one.ToDownload, one.WaitingFiles = int64(e.In.ToUpload), int64(e.In.ToDownload), int64(e.In.Waiting)
			} else {
				one.Size, one.ModifiedAt = e.Size, seconds(e.ModifiedNS)
				one.State, one.Waiting = fileStates[e.State], waitReasons[e.Waiting]
			}
			resp.Entries = append(resp.Entries, one)
		}
		return stream.Send(resp)
	}))
}

func (s *fileService) GetTotals(ctx context.Context, req *daemonv1.GetTotalsRequest) (*daemonv1.GetTotalsResponse, error) {
	t, err := s.files.Totals(ctx, req.GetPath())
	if err != nil {
		return nil, answerFiles("count files", err)
	}
	return &daemonv1.GetTotalsResponse{Files: int64(t.Files), Size: t.Size, ModifiedAt: seconds(t.ModifiedNS),
		ToUpload: int64(t.ToUpload), ToDownload: int64(t.ToDownload), WaitingFiles: int64(t.Waiting)}, nil
}

func (s *fileService) MakeFolder(ctx context.Context, req *daemonv1.MakeFolderRequest) (*daemonv1.MakeFolderResponse, error) {
	path, err := s.files.MakeFolder(ctx, req.GetFolder(), req.GetName())
	if err != nil {
		return nil, answerFiles("make a folder", err)
	}
	return &daemonv1.MakeFolderResponse{Path: path}, nil
}

func (s *fileService) MoveFiles(ctx context.Context, req *daemonv1.MoveFilesRequest) (*daemonv1.MoveFilesResponse, error) {
	results, err := s.files.Move(ctx, req.GetPaths(), req.GetFolder())
	if err != nil {
		return nil, answerFiles("move files", err)
	}
	return &daemonv1.MoveFilesResponse{Results: resultsOf(results)}, nil
}

func (s *fileService) CopyFiles(ctx context.Context, req *daemonv1.CopyFilesRequest) (*daemonv1.CopyFilesResponse, error) {
	results, err := s.files.Copy(ctx, req.GetPaths(), req.GetFolder())
	if err != nil {
		return nil, answerFiles("copy files", err)
	}
	return &daemonv1.CopyFilesResponse{Results: resultsOf(results)}, nil
}

func (s *fileService) DeleteFiles(ctx context.Context, req *daemonv1.DeleteFilesRequest) (*daemonv1.DeleteFilesResponse, error) {
	results, err := s.files.Delete(ctx, req.GetPaths(), req.GetForGood())
	if err != nil {
		return nil, answerFiles("delete files", err)
	}
	return &daemonv1.DeleteFilesResponse{Results: resultsOf(results)}, nil
}

func resultsOf(results []syncengine.Result) []*daemonv1.FileResult {
	out := make([]*daemonv1.FileResult, len(results))
	for i, r := range results {
		out[i] = &daemonv1.FileResult{Path: r.Path, Now: r.Now, Problem: fileProblems[r.Problem], NotSent: int64(r.NotSent)}
	}
	return out
}

func answerFiles(what string, err error) error {
	if errors.Is(err, syncengine.ErrNotAllowed) {
		slog.Warn("can't "+what, "err", err) // the caller only hears that it isn't allowed
	}
	return answerHistory(what, err)
}

// seconds is a time in nanoseconds since 1970 in seconds. 0 stays 0, which is no time.
func seconds(ns int64) int64 { return time.Unix(0, ns).Unix() }
