// Command daemon syncs folders on this computer in the background. The app and
// the renao command control it over a local socket.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"google.golang.org/grpc"

	"daemon/internal/api"
	"daemon/internal/cloud"
	"daemon/internal/config"
	"daemon/internal/database"
	"daemon/internal/folders"
	"daemon/internal/session"
	"daemon/internal/socket"
	"daemon/internal/syncengine"
)

const usage = `usage: daemon

Runs until it's stopped. To sign in or out, use renao.

RENAO_SERVER_URL is the server, http://localhost:8080 if not set.
RENAO_SYNC_FOLDER is a folder to sync, once signed in, until some are chosen in the app.
RENAO_SOCKET is where other programs reach the daemon.`

func main() {
	if len(os.Args) > 1 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := start(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "daemon:", err)
		os.Exit(1)
	}
}

func start(ctx context.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	path, err := socket.Path()
	if err != nil {
		return err
	}
	return run(ctx, cfg, session.Keychain{Account: cfg.ServerURL.String()}, path)
}

// run connects the parts and runs them until ctx ends.
func run(ctx context.Context, cfg config.Config, store session.Store, socketPath string) error {
	listener, err := socket.Listen(socketPath)
	if err != nil {
		return err
	}
	defer listener.Close()
	// After the socket, so that only one daemon uses the database.
	db, err := database.Open(ctx, cfg.Database)
	if err != nil {
		return err
	}
	defer db.Close()
	var first []string
	if cfg.SyncFolder != "" {
		first = append(first, cfg.SyncFolder)
	}
	chosen, err := folders.Open(ctx, db, cfg.Base, first...)
	if err != nil {
		return err
	}
	account := session.NewAccount(session.New(cfg.ServerURL, store))
	server := cloud.New(cfg.ServerURL, account)
	keeper := cloud.NewKeeper(server)
	group := syncengine.NewGroup(db, server, keeper.WaitForKeys, syncengine.Limits{AtOnce: cfg.UploadsAtOnce, Upload: int64(cfg.UploadLimit)})
	if err := group.OpenIn(cfg.Opened); err != nil {
		slog.Warn("can't remove old versions that were opened", "err", err)
	}
	// It has to be done before the database closes.
	var syncing sync.WaitGroup
	defer syncing.Wait()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	defer account.Close()
	syncing.Go(func() { group.Run(ctx, roots(chosen.Watch(ctx))) })
	syncing.Go(func() { follow(account.Watch(ctx), chosen.SetUser) })
	syncing.Go(func() { keeper.Run(ctx, wanted(chosen.Watch(ctx)), chosen.MadeLibrary) })
	srv := api.NewServer(account, chosen, group, group, server, group)
	// Stop rather than GracefulStop, which would wait for everyone who watches.
	defer context.AfterFunc(ctx, srv.Stop)()

	slog.Info("ready", "socket", socketPath, "server", cfg.ServerURL.String())
	if err := srv.Serve(listener); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return fmt.Errorf("serve the API: %w", err)
	}
	return nil
}

// follow makes the folders those of whoever is signed in, until statuses closes. While
// there's no telling who that is, such as without internet, they stay.
func follow(statuses <-chan session.Status, setUser func(id string) error) {
	for status := range statuses {
		var id string
		switch status.State {
		case session.SignedIn:
			id = status.User.ID
		case session.SignedOut:
		default:
			continue
		}
		if err := setUser(id); err != nil {
			slog.Error("can't switch to the folders of who is signed in", "err", err)
		}
	}
}

// roots tells the sync engine which folders to sync, until chosen closes.
func roots(chosen <-chan folders.Status) <-chan []syncengine.Folder {
	return lists(chosen, func(_ string, folder folders.Folder) (syncengine.Folder, bool) {
		// Not whether the server has the library, or it would start again once that's so.
		return syncengine.Folder{ID: folder.ID, Path: folder.Path, Marker: folder.Marker, Library: folder.Library}, true
	})
}

// wanted tells the keeper which libraries sync here, until chosen closes.
func wanted(chosen <-chan folders.Status) <-chan []cloud.Wanted {
	return lists(chosen, func(user string, folder folders.Folder) (cloud.Wanted, bool) {
		return cloud.Wanted{
			User:     user,
			Library:  cloud.Library{ID: folder.Library, Name: folder.Name()},
			OnServer: folder.OnServer,
		}, folder.Library != ""
	})
}

// lists sends something about each folder that isn't inside another, whenever the
// folders change.
func lists[T any](chosen <-chan folders.Status, about func(user string, folder folders.Folder) (T, bool)) <-chan []T {
	out := make(chan []T)
	go func() {
		defer close(out)
		for status := range chosen {
			var list []T
			for _, folder := range status.Roots() {
				if one, ok := about(status.User, folder); ok {
					list = append(list, one)
				}
			}
			out <- list
		}
	}()
	return out
}
