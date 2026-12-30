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
	"slices"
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
RENAO_SYNC_FOLDER is a folder to sync until some are chosen in the app.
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
	go syncFolders(ctx, chosen.Watch(ctx))

	account := session.NewAccount(session.New(cfg.ServerURL, store))
	defer account.Close()
	srv := api.NewServer(account, chosen)
	// Stop rather than GracefulStop, which would wait for everyone who watches.
	defer context.AfterFunc(ctx, srv.Stop)()

	slog.Info("ready", "socket", socketPath, "server", cfg.ServerURL.String())
	if err := srv.Serve(listener); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return fmt.Errorf("serve the API: %w", err)
	}
	return nil
}

// syncFolders syncs whichever folders are chosen until ctx ends.
func syncFolders(ctx context.Context, chosen <-chan folders.Status) {
	syncing := map[string]context.CancelFunc{}
	for status := range chosen {
		var roots []string
		for _, folder := range status.Roots() {
			roots = append(roots, folder.Path)
		}
		for folder, stop := range syncing {
			if !slices.Contains(roots, folder) {
				stop()
				delete(syncing, folder)
			}
		}
		for _, folder := range roots {
			if syncing[folder] == nil {
				ctx, stop := context.WithCancel(ctx)
				syncing[folder] = stop
				go syncFolder(ctx, folder)
			}
		}
	}
}

// syncFolder syncs until ctx ends. A problem with the folder is only logged, so
// that signing in keeps working.
func syncFolder(ctx context.Context, folder string) {
	engine, err := syncengine.New(folder)
	if err == nil {
		err = engine.Run(ctx)
	}
	if err != nil {
		slog.Error("not syncing", "err", err)
	}
}
