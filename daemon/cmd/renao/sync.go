package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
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
	if resp.GetPaused() {
		fmt.Fprintln(out, "Paused. Go on with: renao resume")
	}
	if limit := resp.GetUploadLimit(); limit > 0 {
		fmt.Fprintf(out, "Uploads up to %s a second\n", size(limit))
	}
	for _, folder := range resp.GetFolders() {
		fmt.Fprintf(out, "%s: %s\n", printable(folder.GetPath()), describeFolder(folder))
	}
	return nil
}

func setPaused(ctx context.Context, client daemonv1.SyncServiceClient, paused bool, out io.Writer) error {
	if _, err := client.SetPaused(ctx, &daemonv1.SetPausedRequest{Paused: paused}); err != nil {
		return err
	}
	if paused {
		fmt.Fprintln(out, "Paused")
	} else {
		fmt.Fprintln(out, "Syncing goes on")
	}
	return nil
}

func limitUploads(ctx context.Context, client daemonv1.SyncServiceClient, limit string, out io.Writer) error {
	kilobytes, err := strconv.ParseInt(limit, 10, 64)
	if limit == "off" {
		kilobytes, err = 0, nil
	} else if err != nil || kilobytes < 1 || kilobytes > 100_000_000 {
		return errors.New("the limit must be a number of KB from 1 to 100000000, or off")
	}
	if _, err := client.SetUploadLimit(ctx, &daemonv1.SetUploadLimitRequest{BytesPerSecond: kilobytes * 1000}); err != nil {
		return err
	}
	if kilobytes == 0 {
		fmt.Fprintln(out, "Uploads are as fast as they can")
	} else {
		fmt.Fprintf(out, "Uploads up to %s a second\n", size(kilobytes*1000))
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
		parts = append(parts, number(n)+" changed elsewhere too")
	}
	if n := folder.GetNameTaken(); n > 0 {
		parts = append(parts, number(n)+" with a name that's taken")
	}
	if n := folder.GetFailing(); n > 0 {
		parts = append(parts, number(n)+" can't be uploaded")
	}
	if n := folder.GetToDownload(); n > 0 {
		parts = append(parts, fmt.Sprintf("%s to download (%s)", count(n, "file"), size(folder.GetToDownloadBytes())))
	}
	if n := folder.GetNotDownloaded(); n > 0 {
		parts = append(parts, number(n)+" can't be downloaded")
	}
	if n := folder.GetSkipped(); n > 0 {
		parts = append(parts, number(n)+" not synced")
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
	return number(n) + " " + what
}

// number writes 1204 as 1,204.
func number(n int64) string {
	digits := strconv.FormatInt(n, 10)
	for at := len(digits) - 3; at > 0; at -= 3 {
		digits = digits[:at] + "," + digits[at:]
	}
	return digits
}

// size writes a number of bytes with at least two digits, such as 3.2 GB or 120 MB.
func size(bytes int64) string {
	if bytes < 1000 {
		return count(bytes, "byte")
	}
	names, unit := []string{"KB", "MB", "GB", "TB"}, int64(1000)
	for ; len(names) > 1 && bytes+unit/2 >= 1000*unit; unit *= 1000 {
		names = names[1:]
	}
	if tenths := (bytes + unit/20) / (unit / 10); tenths < 100 {
		return fmt.Sprintf("%d.%d %s", tenths/10, tenths%10, names[0])
	}
	return number((bytes+unit/2)/unit) + " " + names[0]
}

var kinds = map[daemonv1.ChangeKind]string{
	daemonv1.ChangeKind_CHANGE_KIND_ADDED:    "added",
	daemonv1.ChangeKind_CHANGE_KIND_EDITED:   "edited",
	daemonv1.ChangeKind_CHANGE_KIND_MOVED:    "moved",
	daemonv1.ChangeKind_CHANGE_KIND_DELETED:  "deleted",
	daemonv1.ChangeKind_CHANGE_KIND_DOWNLOAD: "download",
}

// waitReasons say why a file isn't uploaded or downloaded for now.
var waitReasons = map[daemonv1.WaitReason]string{
	daemonv1.WaitReason_WAIT_REASON_OUTDATED:   "changed elsewhere too",
	daemonv1.WaitReason_WAIT_REASON_NAME_TAKEN: "the name is taken",
	daemonv1.WaitReason_WAIT_REASON_UNREADABLE: "can't be read",
	daemonv1.WaitReason_WAIT_REASON_TOO_LARGE:  "too large",
	daemonv1.WaitReason_WAIT_REASON_FAILING:    "sending fails",
	daemonv1.WaitReason_WAIT_REASON_NO_ROOM:    "no room on this computer",
	daemonv1.WaitReason_WAIT_REASON_UNWRITABLE: "can't be saved here",

	daemonv1.WaitReason_WAIT_REASON_STORAGE_FULL: "your storage is full",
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
			why := waitReasons[change.GetWaiting()]
			if computers := change.GetComputers(); len(computers) > 0 {
				why = "changed on " + names(computers) + " too"
			}
			if change.GetKind() == daemonv1.ChangeKind_CHANGE_KIND_DOWNLOAD && change.GetWaiting() == daemonv1.WaitReason_WAIT_REASON_FAILING {
				why = "downloading fails"
			}
			if why != "" {
				fmt.Fprintf(out, ", %s", why)
			}
			fmt.Fprintln(out)
		}
	}
	if folder == "" {
		fmt.Fprintln(out, "Nothing is waiting")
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

// names lists computers, such as MacBook Pro and iMac. Each name is in it once.
func names(computers []string) string {
	var list []string
	for _, computer := range computers {
		if name := printable(computer); !slices.Contains(list, name) {
			list = append(list, name)
		}
	}
	if len(list) < 2 {
		return strings.Join(list, "")
	}
	last := len(list) - 1
	return strings.Join(list[:last], ", ") + " and " + list[last]
}

var choices = map[string]daemonv1.SettleChoice{
	"mine":   daemonv1.SettleChoice_SETTLE_CHOICE_MINE,
	"theirs": daemonv1.SettleChoice_SETTLE_CHOICE_THEIRS,
	"both":   daemonv1.SettleChoice_SETTLE_CHOICE_BOTH,
}

// settle settles a file, or all of them in a folder. It fails if some of them still have two edits.
func settle(ctx context.Context, client daemonv1.SyncServiceClient, path, choice, computer string, out io.Writer) error {
	req := &daemonv1.SettleRequest{Choice: choices[choice], Computer: computer}
	if req.Choice == daemonv1.SettleChoice_SETTLE_CHOICE_UNSPECIFIED {
		return errors.New("choose mine, theirs or both")
	}
	if computer != "" && req.Choice != daemonv1.SettleChoice_SETTLE_CHOICE_THEIRS {
		return errors.New("a computer is only for theirs")
	}
	var err error
	if req.Path, err = filepath.Abs(path); err != nil {
		return err
	}
	stream, err := client.Settle(ctx, req)
	if err != nil {
		return err
	}
	var settled int64
	var left []*daemonv1.Unsettled
	for {
		var resp *daemonv1.SettleResponse
		if resp, err = stream.Recv(); err != nil {
			break
		}
		settled += resp.GetSettled()
		left = append(left, resp.GetUnsettled()...)
	}
	// Also if it broke off, because these are settled.
	if settled > 0 {
		fmt.Fprintf(out, "%s settled\n", count(settled, "file"))
	}
	for _, file := range left {
		fmt.Fprintf(out, "%s: %s\n", printable(fromHere(file.GetPath())), whyUnsettled(file, computer))
	}
	switch {
	case !errors.Is(err, io.EOF):
		return err
	case len(left) == 1:
		return errors.New("1 file isn't settled")
	case len(left) > 1:
		return fmt.Errorf("%s aren't settled", count(int64(len(left)), "file"))
	case settled == 0:
		fmt.Fprintln(out, "Nothing to settle")
	}
	return nil
}

// whyUnsettled says what to do about a file that still has two edits, after somebody asked for the version
// from computer, if that isn't empty.
func whyUnsettled(file *daemonv1.Unsettled, computer string) string {
	switch file.GetProblem() {
	case daemonv1.SettleProblem_SETTLE_PROBLEM_SYNCING:
		return "still syncing. Try again in a moment"
	case daemonv1.SettleProblem_SETTLE_PROBLEM_CHANGED:
		return "changed again just now. Look at it once more"
	case daemonv1.SettleProblem_SETTLE_PROBLEM_WHICH:
		var same []string
		for _, other := range file.GetComputers() {
			if strings.EqualFold(other, computer) {
				same = append(same, other)
			}
		}
		if len(same) > 1 {
			return "changed more than once on " + printable(same[0]) + ". Settle it on the computer that has the right one: renao settle <file> mine"
		}
		return "changed on " + names(file.GetComputers()) + ". Say which one: renao settle <file> theirs <computer>"
	default:
		return "can't be settled"
	}
}

// fromHere returns a full path as seen from the current folder, if it's in there.
func fromHere(path string) string {
	here, err := os.Getwd()
	if err != nil {
		return path
	}
	if inside, err := filepath.Rel(here, path); err == nil && filepath.IsLocal(inside) {
		return inside
	}
	return path
}
