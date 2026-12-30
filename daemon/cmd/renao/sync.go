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
	if n := folder.GetChanges(); n > 0 {
		parts[0] = count(n, "change") + " to upload"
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
		if status.Code(err) == codes.Unimplemented {
			return errors.New("The daemon is too old for this. Update it.")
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
