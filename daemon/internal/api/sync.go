package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"daemon/internal/api/daemonv1"
	"daemon/internal/cloud"
	"daemon/internal/session"
	"daemon/internal/syncengine"
)

// Sync is what the API needs to show and change what syncs.
type Sync interface {
	Watch(ctx context.Context) <-chan syncengine.Overview
	TryNow(ctx context.Context, path string) error
	Rename(ctx context.Context, file, name string) error
	SetPaused(ctx context.Context, paused bool) error
	SetUploadLimit(ctx context.Context, bytes int64) error
	Changes(ctx context.Context, stuck bool, each func(folder string, files []syncengine.Unsent) error) error
	Finished(ctx context.Context, since time.Time) ([]syncengine.Finished, error)
	Settle(ctx context.Context, path string, choice syncengine.Choice, computer string, each func(settled int, left []syncengine.Unsettled) error) error
}

// The same as for RENAO_UPLOAD_LIMIT.
const (
	minUploadLimit = 1000
	maxUploadLimit = 100_000_000_000
)

type syncService struct {
	daemonv1.UnimplementedSyncServiceServer
	sync Sync
}

var phases = map[syncengine.Phase]daemonv1.FolderPhase{
	syncengine.Looking:  daemonv1.FolderPhase_FOLDER_PHASE_LOOKING,
	syncengine.Watching: daemonv1.FolderPhase_FOLDER_PHASE_WATCHING,
	syncengine.Away:     daemonv1.FolderPhase_FOLDER_PHASE_AWAY,
}

var changeKinds = map[syncengine.Change]daemonv1.ChangeKind{
	syncengine.Added:    daemonv1.ChangeKind_CHANGE_KIND_ADDED,
	syncengine.Edited:   daemonv1.ChangeKind_CHANGE_KIND_EDITED,
	syncengine.Moved:    daemonv1.ChangeKind_CHANGE_KIND_MOVED,
	syncengine.Deleted:  daemonv1.ChangeKind_CHANGE_KIND_DELETED,
	syncengine.Download: daemonv1.ChangeKind_CHANGE_KIND_DOWNLOAD,
	syncengine.Closed:   daemonv1.ChangeKind_CHANGE_KIND_FOLDER,
}

var waitReasons = map[syncengine.Reason]daemonv1.WaitReason{
	syncengine.Outdated:   daemonv1.WaitReason_WAIT_REASON_OUTDATED,
	syncengine.NameTaken:  daemonv1.WaitReason_WAIT_REASON_NAME_TAKEN,
	syncengine.Unreadable: daemonv1.WaitReason_WAIT_REASON_UNREADABLE,
	syncengine.TooLarge:   daemonv1.WaitReason_WAIT_REASON_TOO_LARGE,
	syncengine.Failing:    daemonv1.WaitReason_WAIT_REASON_FAILING,
	syncengine.NoRoom:     daemonv1.WaitReason_WAIT_REASON_NO_ROOM,
	syncengine.Unwritable: daemonv1.WaitReason_WAIT_REASON_UNWRITABLE,

	syncengine.StorageFull: daemonv1.WaitReason_WAIT_REASON_STORAGE_FULL,
}

var choices = map[daemonv1.SettleChoice]syncengine.Choice{
	daemonv1.SettleChoice_SETTLE_CHOICE_MINE:   syncengine.Mine,
	daemonv1.SettleChoice_SETTLE_CHOICE_THEIRS: syncengine.Theirs,
	daemonv1.SettleChoice_SETTLE_CHOICE_BOTH:   syncengine.Both,
}

var settleProblems = map[syncengine.Problem]daemonv1.SettleProblem{
	syncengine.Syncing: daemonv1.SettleProblem_SETTLE_PROBLEM_SYNCING,
	syncengine.Which:   daemonv1.SettleProblem_SETTLE_PROBLEM_WHICH,
	syncengine.Changed: daemonv1.SettleProblem_SETTLE_PROBLEM_CHANGED,
}

func (s *syncService) WatchSync(_ *daemonv1.WatchSyncRequest, stream grpc.ServerStreamingServer[daemonv1.WatchSyncResponse]) error {
	for now := range s.sync.Watch(stream.Context()) {
		resp := &daemonv1.WatchSyncResponse{Paused: now.Paused, UploadLimit: now.UploadLimit, Offline: now.Offline,
			UploadSpeed: now.UploadSpeed, DownloadSpeed: now.DownloadSpeed, Revision: now.Revision}
		if !now.SyncedAt.IsZero() {
			resp.SyncedAt = now.SyncedAt.Unix()
		}
		for _, file := range now.Transfers {
			resp.Transfers = append(resp.Transfers, &daemonv1.Transfer{Folder: file.Folder, Path: file.Path, Download: file.Download, Done: file.Done, Total: file.Total})
		}
		for _, state := range now.Folders {
			resp.Folders = append(resp.Folders, &daemonv1.FolderSync{
				Path:            state.Folder.Path,
				Phase:           phases[state.Phase],
				Changes:         int64(state.Changes),
				Skipped:         int64(state.Skipped),
				Unreadable:      int64(state.Unreadable),
				Outdated:        int64(state.Outdated),
				NameTaken:       int64(state.NameTaken),
				Failing:         int64(state.Failing),
				ToDownload:      int64(state.ToDownload),
				ToDownloadBytes: state.ToDownloadBytes,
				NotDownloaded:   int64(state.NotDownloaded),
				ToUploadBytes:   state.ToUploadBytes,
			})
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
	return nil
}

func (s *syncService) SetPaused(ctx context.Context, req *daemonv1.SetPausedRequest) (*daemonv1.SetPausedResponse, error) {
	if err := s.sync.SetPaused(ctx, req.GetPaused()); err != nil {
		return nil, err
	}
	return &daemonv1.SetPausedResponse{}, nil
}

func (s *syncService) SetUploadLimit(ctx context.Context, req *daemonv1.SetUploadLimitRequest) (*daemonv1.SetUploadLimitResponse, error) {
	limit := req.GetBytesPerSecond()
	if limit != 0 && (limit < minUploadLimit || limit > maxUploadLimit) {
		return nil, status.Errorf(codes.InvalidArgument, "the limit must be 0, or from %d to %d", minUploadLimit, int64(maxUploadLimit))
	}
	if err := s.sync.SetUploadLimit(ctx, limit); err != nil {
		return nil, err
	}
	return &daemonv1.SetUploadLimitResponse{}, nil
}

func (s *syncService) ListFinished(ctx context.Context, req *daemonv1.ListFinishedRequest) (*daemonv1.ListFinishedResponse, error) {
	files, err := s.sync.Finished(ctx, time.Unix(req.GetSince(), 0))
	if err != nil {
		return nil, err
	}
	resp := &daemonv1.ListFinishedResponse{}
	for _, file := range files {
		resp.Files = append(resp.Files, &daemonv1.FinishedFile{Folder: file.Folder, Path: file.Path, Size: file.Size, Download: file.Download, At: file.At.Unix()})
	}
	return resp, nil
}

func (s *syncService) ListChanges(req *daemonv1.ListChangesRequest, stream grpc.ServerStreamingServer[daemonv1.ListChangesResponse]) error {
	return s.sync.Changes(stream.Context(), req.GetStuck(), func(folder string, files []syncengine.Unsent) error {
		resp := &daemonv1.ListChangesResponse{Folder: folder}
		for _, file := range files {
			resp.Changes = append(resp.Changes, &daemonv1.FileChange{
				Path:      file.Path,
				Kind:      changeKinds[file.Change],
				MovedFrom: file.MovedFrom,
				Waiting:   waitReasons[file.Waiting],
				Computers: file.Computers,
				Size:      file.Stat.Size,
				Kept:      file.Kept,
				RetryAt:   file.RetryAt,
				Other:     file.Other,
			})
		}
		return stream.Send(resp)
	})
}

func (s *syncService) TryNow(ctx context.Context, req *daemonv1.TryNowRequest) (*daemonv1.TryNowResponse, error) {
	if err := s.sync.TryNow(ctx, req.GetPath()); err != nil {
		return nil, answer("try files again", err)
	}
	return &daemonv1.TryNowResponse{}, nil
}

func (s *syncService) RenameFile(ctx context.Context, req *daemonv1.RenameFileRequest) (*daemonv1.RenameFileResponse, error) {
	err := s.sync.Rename(ctx, req.GetPath(), req.GetName())
	if errors.Is(err, syncengine.ErrCantRename) {
		slog.Warn("can't rename a file", "err", err)
	}
	if err != nil {
		return nil, answerHistory("rename a file", err)
	}
	return &daemonv1.RenameFileResponse{}, nil
}

func (s *syncService) Settle(req *daemonv1.SettleRequest, stream grpc.ServerStreamingServer[daemonv1.SettleResponse]) error {
	choice, ok := choices[req.GetChoice()]
	if !ok {
		return status.Error(codes.InvalidArgument, "choose mine, theirs or both")
	}
	if req.GetComputer() != "" && choice != syncengine.Theirs {
		return status.Error(codes.InvalidArgument, "a computer is only for theirs")
	}
	err := s.sync.Settle(stream.Context(), req.GetPath(), choice, req.GetComputer(), func(settled int, left []syncengine.Unsettled) error {
		resp := &daemonv1.SettleResponse{Settled: int64(settled)}
		for _, file := range left {
			resp.Unsettled = append(resp.Unsettled, &daemonv1.Unsettled{Path: file.Path, Problem: settleProblems[file.Why], Computers: file.Computers})
		}
		return stream.Send(resp)
	})
	return answer("settle files", err)
}

// answer turns what the engine says into an error for the caller. what is what it was doing.
func answer(what string, err error) error {
	switch {
	case errors.Is(err, syncengine.ErrNoFolder):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, session.ErrSignedOut), errors.Is(err, cloud.ErrSignedOut):
		return errSignedOut
	case errors.Is(err, syncengine.ErrNoAnswer):
		slog.Warn("can't "+what, "err", err)
		// Not Unavailable, which means that the daemon isn't running.
		return status.Error(codes.FailedPrecondition, "can't reach the server")
	}
	return err
}
