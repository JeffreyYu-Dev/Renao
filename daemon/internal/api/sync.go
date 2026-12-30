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
	Changes(ctx context.Context, each func(folder string, files []syncengine.File) error) error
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
	syncengine.Added:   daemonv1.ChangeKind_CHANGE_KIND_ADDED,
	syncengine.Edited:  daemonv1.ChangeKind_CHANGE_KIND_EDITED,
	syncengine.Moved:   daemonv1.ChangeKind_CHANGE_KIND_MOVED,
	syncengine.Deleted: daemonv1.ChangeKind_CHANGE_KIND_DELETED,
}

func (s *syncService) WatchSync(_ *daemonv1.WatchSyncRequest, stream grpc.ServerStreamingServer[daemonv1.WatchSyncResponse]) error {
	for states := range s.sync.Watch(stream.Context()) {
		resp := &daemonv1.WatchSyncResponse{}
		for _, state := range states {
			resp.Folders = append(resp.Folders, &daemonv1.FolderSync{
				Path:       state.Folder.Path,
				Phase:      phases[state.Phase],
				Changes:    int64(state.Changes),
				Skipped:    int64(state.Skipped),
				Unreadable: int64(state.Unreadable),
			})
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
	return nil
}

func (s *syncService) ListChanges(_ *daemonv1.ListChangesRequest, stream grpc.ServerStreamingServer[daemonv1.ListChangesResponse]) error {
	return s.sync.Changes(stream.Context(), func(folder string, files []syncengine.File) error {
		resp := &daemonv1.ListChangesResponse{Folder: folder}
		for _, file := range files {
			resp.Changes = append(resp.Changes, &daemonv1.FileChange{
				Path:      file.Path,
				Kind:      changeKinds[file.Change],
				MovedFrom: file.MovedFrom,
			})
		}
		return stream.Send(resp)
	})
}
