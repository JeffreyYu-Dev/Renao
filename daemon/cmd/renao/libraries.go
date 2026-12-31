package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"text/tabwriter"

	"daemon/internal/api/daemonv1"
)

func showLibraries(ctx context.Context, client daemonv1.LibraryServiceClient, out io.Writer) error {
	resp, err := client.ListLibraries(ctx, &daemonv1.ListLibrariesRequest{})
	if err != nil {
		return err
	}
	if len(resp.GetLibraries()) == 0 {
		fmt.Fprintln(out, "No libraries yet. Choose a folder in the app")
		return nil
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, library := range resp.GetLibraries() {
		where := "not on this computer"
		if folder := library.GetFolder(); folder != "" {
			where = printable(folder)
		}
		fmt.Fprintf(table, "%s\t%s\t%s\n", printable(library.GetName()), library.GetId(), where)
	}
	return table.Flush()
}

// connect syncs a folder with the library that has this name or id. Without a folder,
// the daemon makes one.
func connect(ctx context.Context, client daemonv1.LibraryServiceClient, nameOrID, folder string, out io.Writer) error {
	if folder != "" {
		var err error
		if folder, err = filepath.Abs(folder); err != nil {
			return err
		}
	}
	list, err := client.ListLibraries(ctx, &daemonv1.ListLibrariesRequest{})
	if err != nil {
		return err
	}
	library, err := find(list.GetLibraries(), nameOrID)
	if err != nil {
		return err
	}
	resp, err := client.ConnectLibrary(ctx, &daemonv1.ConnectLibraryRequest{LibraryId: library.GetId(), Folder: folder})
	if err != nil {
		return err
	}
	name := printable(library.GetName())
	switch resp.GetProblem() {
	case daemonv1.ConnectProblem_CONNECT_PROBLEM_UNSPECIFIED:
		fmt.Fprintf(out, "%s syncs with %s\n", name, printable(resp.GetFolder()))
		return nil
	case daemonv1.ConnectProblem_CONNECT_PROBLEM_NOT_FOUND:
		return noLibrary(nameOrID)
	case daemonv1.ConnectProblem_CONNECT_PROBLEM_CANT_OPEN:
		return fmt.Errorf("can't open %s", printable(resp.GetFolder()))
	case daemonv1.ConnectProblem_CONNECT_PROBLEM_OVERLAPS:
		return fmt.Errorf("%s is inside or around %s, which already syncs", printable(resp.GetFolder()), printable(resp.GetOtherFolder()))
	case daemonv1.ConnectProblem_CONNECT_PROBLEM_ALREADY_HERE:
		return fmt.Errorf("%s already syncs with %s", name, printable(resp.GetOtherFolder()))
	case daemonv1.ConnectProblem_CONNECT_PROBLEM_NEEDS_FOLDER:
		return errors.New("choose a folder for it: renao connect <library> <folder>")
	default:
		return errors.New("that didn't work. The daemon's log says why")
	}
}

func find(libraries []*daemonv1.Library, nameOrID string) (*daemonv1.Library, error) {
	var found []*daemonv1.Library
	for _, library := range libraries {
		if library.GetId() == nameOrID {
			return library, nil
		}
		if library.GetName() == nameOrID {
			found = append(found, library)
		}
	}
	switch len(found) {
	case 0:
		return nil, noLibrary(nameOrID)
	case 1:
		return found[0], nil
	default:
		return nil, fmt.Errorf("%d libraries are called %q. Use the id. See: renao libraries", len(found), nameOrID)
	}
}

func noLibrary(nameOrID string) error {
	return fmt.Errorf("there's no library %q. See: renao libraries", nameOrID)
}
