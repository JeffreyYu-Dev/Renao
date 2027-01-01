package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"daemon/internal/api/daemonv1"
)

// moment writes a time in seconds as it is on this computer's clock.
func moment(seconds int64) string { return time.Unix(seconds, 0).Format("2006-01-02 15:04") }

func showHistory(ctx context.Context, client daemonv1.HistoryServiceClient, path string, out io.Writer) error {
	full, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	stream, err := client.ListVersions(ctx, &daemonv1.ListVersionsRequest{Path: full})
	if err != nil {
		return err
	}
	width := 0
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, v := range resp.GetVersions() {
			name := fmt.Sprint("v", v.GetNumber())
			width = max(width, len(name)) // the first one is the longest
			about := []string{printable(v.GetComputer())}
			if v.GetTitle() != "" {
				about = append(about, printable(v.GetTitle()))
			}
			if v.GetTag() != "" {
				about = append(about, "tag "+printable(v.GetTag()))
			}
			if v.GetNewest() {
				about = append(about, "newest")
			}
			if v.GetOtherEdit() {
				about = append(about, "the other edit")
			}
			fmt.Fprintf(out, "%-*s  %s  %9s  %s\n", width, name, moment(v.GetCreatedAt()), size(v.GetSize()), strings.Join(about, ", "))
		}
	}
}

func showDeleted(ctx context.Context, client daemonv1.HistoryServiceClient, now time.Time, out io.Writer) error {
	stream, err := client.ListDeleted(ctx, &daemonv1.ListDeletedRequest{})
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
		for _, f := range resp.GetFiles() {
			fmt.Fprintf(out, "  %s  %9s  %s, %s\n", moment(f.GetDeletedAt()), size(f.GetSize()), printable(f.GetPath()), left(f.GetGoneAt()-now.Unix()))
		}
	}
	if folder == "" {
		fmt.Fprintln(out, "Nothing was deleted in the last 30 days")
	}
	return nil
}

// left says how long a deleted file is still there.
func left(seconds int64) string {
	const day = 24 * 60 * 60
	if seconds < day {
		return "less than a day left"
	}
	return count(seconds/day, "day") + " left"
}

// restore brings a deleted file back, or makes an old version the newest.
func restore(ctx context.Context, client daemonv1.HistoryServiceClient, path, version string, out io.Writer) error {
	req := &daemonv1.RestoreRequest{}
	if version != "" {
		number, err := versionNumber(version)
		if err != nil {
			return err
		}
		req.Version = number
	}
	var err error
	if req.Path, err = filepath.Abs(path); err != nil {
		return err
	}
	resp, err := client.Restore(ctx, req)
	if err != nil {
		return err
	}
	switch name := printable(path); {
	case req.Version == 0:
		fmt.Fprintf(out, "%s is back\n", name)
	case req.Version == resp.GetVersion():
		fmt.Fprintf(out, "%s is version %d\n", name, req.Version)
	default:
		fmt.Fprintf(out, "%s is as it was in version %d. That's version %d now\n", name, req.Version, resp.GetVersion())
	}
	return nil
}

// versionNumber reads a version as it's in the history, such as v7.
func versionNumber(version string) (int64, error) {
	number, err := strconv.ParseInt(strings.TrimPrefix(version, "v"), 10, 32)
	if err != nil || number < 1 {
		return 0, fmt.Errorf("%q isn't a version. To list them: renao history <file>", version)
	}
	return number, nil
}

// nameVersion gives a version a title, or takes that away if it's empty.
func nameVersion(ctx context.Context, client daemonv1.HistoryServiceClient, path, version, title string, out io.Writer) error {
	number, err := versionNumber(version)
	if err != nil {
		return err
	}
	full, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err := client.NameVersion(ctx, &daemonv1.NameVersionRequest{Path: full, Version: number, Title: &title}); err != nil {
		return err
	}
	if title == "" {
		fmt.Fprintf(out, "Version %d of %s has no title now\n", number, printable(path))
	} else {
		fmt.Fprintf(out, "Version %d of %s is called %s now\n", number, printable(path), printable(title))
	}
	return nil
}
