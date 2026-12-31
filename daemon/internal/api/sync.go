package api

import (
	"context"

	"google.golang.org/grpc"

	"daemon/internal/api/daemonv1"
	"daemon/internal/syncengine"
)

// Sync is what the API needs to show what syncs.
type Sync interface {
	Watch(ctx context.Context) <-chan []syncengine.State
	Changes(ctx context.Context, each func(folder string, files []syncengine.Unsent) error) error
}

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
}

var waitReasons = map[syncengine.Reason]daemonv1.WaitReason{
	syncengine.Outdated:   daemonv1.WaitReason_WAIT_REASON_OUTDATED,
	syncengine.NameTaken:  daemonv1.WaitReason_WAIT_REASON_NAME_TAKEN,
	syncengine.Unreadable: daemonv1.WaitReason_WAIT_REASON_UNREADABLE,
	syncengine.TooLarge:   daemonv1.WaitReason_WAIT_REASON_TOO_LARGE,
	syncengine.Failing:    daemonv1.WaitReason_WAIT_REASON_FAILING,
	syncengine.NoRoom:     daemonv1.WaitReason_WAIT_REASON_NO_ROOM,
	syncengine.Unwritable: daemonv1.WaitReason_WAIT_REASON_UNWRITABLE,
}

func (s *syncService) WatchSync(_ *daemonv1.WatchSyncRequest, stream grpc.ServerStreamingServer[daemonv1.WatchSyncResponse]) error {
	for states := range s.sync.Watch(stream.Context()) {
		resp := &daemonv1.WatchSyncResponse{}
		for _, state := range states {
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
			})
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
	return nil
}

func (s *syncService) ListChanges(_ *daemonv1.ListChangesRequest, stream grpc.ServerStreamingServer[daemonv1.ListChangesResponse]) error {
	return s.sync.Changes(stream.Context(), func(folder string, files []syncengine.Unsent) error {
		resp := &daemonv1.ListChangesResponse{Folder: folder}
		for _, file := range files {
			resp.Changes = append(resp.Changes, &daemonv1.FileChange{
				Path:      file.Path,
				Kind:      changeKinds[file.Change],
				MovedFrom: file.MovedFrom,
				Waiting:   waitReasons[file.Waiting],
			})
		}
		return stream.Send(resp)
	})
}
