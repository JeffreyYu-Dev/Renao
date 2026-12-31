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
	chosen, err := folders.Open(ctx, db, first...)
	if err != nil {
		return err
	}
	group := syncengine.NewGroup(db)
	// It has to be done before the database closes.
	var syncing sync.WaitGroup
	defer syncing.Wait()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	syncing.Go(func() { group.Run(ctx, roots(chosen.Watch(ctx))) })

	account := session.NewAccount(session.New(cfg.ServerURL, store))
	defer account.Close()
	syncing.Go(func() { follow(account.Watch(ctx), chosen.SetUser) })
	srv := api.NewServer(account, chosen, group)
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
	out := make(chan []syncengine.Folder)
	go func() {
		defer close(out)
		for status := range chosen {
			var list []syncengine.Folder
			for _, folder := range status.Roots() {
				// Without the library, or it would start again once the server has that.
				list = append(list, syncengine.Folder{ID: folder.ID, Path: folder.Path, Marker: folder.Marker})
			}
			out <- list
		}
	}()
	return out
}
