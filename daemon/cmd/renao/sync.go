package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"daemon/internal/api/daemonv1"
)

// showFolders leaves the folders out if the daemon is too old to know.
func showFolders(ctx context.Context, client daemonv1.SyncServiceClient, out io.Writer) error {
	stream, err := client.WatchSync(ctx, &daemonv1.WatchSyncRequest{})
	if err != nil {
		return err
	}
	resp, err := stream.Recv()
	if status.Code(err) == codes.Unimplemented {
		return nil
	}
	if err != nil {
		return err
	}
	for _, folder := range resp.GetFolders() {
		fmt.Fprintf(out, "%s: %s\n", printable(folder.GetPath()), describeFolder(folder))
	}
	return nil
}

func describeFolder(folder *daemonv1.FolderSync) string {
	switch folder.GetPhase() {
	case daemonv1.FolderPhase_FOLDER_PHASE_AWAY:
		return "not connected"
	case daemonv1.FolderPhase_FOLDER_PHASE_LOOKING:
		return "looking for changes"
	}
	parts := []string{"nothing to upload"}
	if n := folder.GetChanges() - folder.GetOutdated() - folder.GetNameTaken() - folder.GetFailing(); n > 0 {
		parts[0] = count(n, "change") + " to upload"
	}
	if n := folder.GetOutdated(); n > 0 {
		parts = append(parts, fmt.Sprintf("%d changed elsewhere too", n))
	}
	if n := folder.GetNameTaken(); n > 0 {
		parts = append(parts, fmt.Sprintf("%d with a name that's taken", n))
	}
	if n := folder.GetFailing(); n > 0 {
		parts = append(parts, fmt.Sprintf("%d can't be uploaded", n))
	}
	if n := folder.GetSkipped(); n > 0 {
		parts = append(parts, fmt.Sprintf("%d not synced", n))
	}
	if n := folder.GetUnreadable(); n > 0 {
		parts = append(parts, count(n, "folder")+" can't be read")
	}
	return strings.Join(parts, ", ")
}

func count(n int64, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

var kinds = map[daemonv1.ChangeKind]string{
	daemonv1.ChangeKind_CHANGE_KIND_ADDED:   "added",
	daemonv1.ChangeKind_CHANGE_KIND_EDITED:  "edited",
	daemonv1.ChangeKind_CHANGE_KIND_MOVED:   "moved",
	daemonv1.ChangeKind_CHANGE_KIND_DELETED: "deleted",
}

// waitReasons say why a change isn't uploaded for now.
var waitReasons = map[daemonv1.WaitReason]string{
	daemonv1.WaitReason_WAIT_REASON_OUTDATED:   "changed elsewhere too",
	daemonv1.WaitReason_WAIT_REASON_NAME_TAKEN: "the name is taken",
	daemonv1.WaitReason_WAIT_REASON_UNREADABLE: "can't be read",
	daemonv1.WaitReason_WAIT_REASON_TOO_LARGE:  "too large",
	daemonv1.WaitReason_WAIT_REASON_FAILING:    "sending fails",
}

func showChanges(ctx context.Context, client daemonv1.SyncServiceClient, out io.Writer) error {
	stream, err := client.ListChanges(ctx, &daemonv1.ListChangesRequest{})
	if err != nil {
		return err
	}
	folder := ""
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if resp.GetFolder() != folder {
			folder = resp.GetFolder()
			fmt.Fprintln(out, printable(folder))
		}
		for _, change := range resp.GetChanges() {
			fmt.Fprintf(out, "  %-8s %s", kinds[change.GetKind()], printable(change.GetPath()))
			if from := change.GetMovedFrom(); from != "" {
				fmt.Fprintf(out, ", from %s", printable(from))
			}
			if why := waitReasons[change.GetWaiting()]; why != "" {
				fmt.Fprintf(out, ", %s", why)
			}
			fmt.Fprintln(out)
		}
	}
	if folder == "" {
		fmt.Fprintln(out, "Nothing to upload")
	}
	return nil
}

// printable quotes a path that could upset the terminal.
func printable(path string) string {
	if strings.ContainsFunc(path, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(path)
	}
	return path
}
