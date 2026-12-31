// Command server runs the Renao API. .env.example lists its settings.
package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"

	"server/internal/auth"
	"server/internal/bucket"
	"server/internal/config"
	"server/internal/database"
	"server/internal/files"
	"server/internal/httpapi"
	"server/internal/keys"
	"server/internal/libraries"
)

const (
	cleanupInterval = time.Hour
	shutdownTimeout = 10 * time.Second
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	// Real environment variables win over the file, which is for development.
	if err := godotenv.Load(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read .env: %w", err)
	}
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("settings: %w", err)
	}
	signer, err := auth.NewSigner(cfg.JWTSecret)
	if err != nil {
		return fmt.Errorf("JWT_SECRET: %w", err)
	}

	wrapper, err := keys.NewLocal(cfg.MasterKey)
	if err != nil {
		return fmt.Errorf("MASTER_KEY: %w", err)
	}

	db, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := database.Migrate(ctx, db); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	library := libraries.NewService(db, wrapper)
	if err := library.CheckMasterKey(ctx); errors.Is(err, keys.ErrCantOpen) {
		return fmt.Errorf("MASTER_KEY isn't the one that was used before: %w", err)
	} else if err != nil {
		return fmt.Errorf("check MASTER_KEY: %w", err)
	}

	chunks := bucket.New(cfg.Bucket)
	if err := chunks.Check(ctx); err != nil {
		slog.Error("files can't be uploaded", "err", err) // but people can sign in
	}

	service := auth.NewService(db, signer)
	var remover files.Remover
	if cfg.Cleanup != nil {
		remover = bucket.NewRemover(*cfg.Cleanup)
	} else {
		slog.Warn("nothing is deleted from the bucket, because BUCKET_CLEANUP_KEY isn't set")
	}
	go cleanUp(ctx, service, files.NewCleaner(db, remover))
	fileService := files.NewService(db, chunks, cfg.StorageLimit)
	// It ends before the server stops, or that would wait for everyone who watches.
	go fileService.Listen(ctx)

	handler, err := httpapi.New(httpapi.Options{
		Auth:              service,
		Libraries:         library,
		Files:             fileService,
		Signer:            signer,
		Providers:         cfg.Providers,
		PublicURL:         cfg.PublicURL,
		WebURL:            cfg.WebURL,
		MobileRedirectURI: cfg.MobileRedirectURI,
	})
	if err != nil {
		return err
	}
	return serve(ctx, &http.Server{
		Addr:              cfg.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	})
}

// serve runs srv until ctx ends, then lets open requests finish.
func serve(ctx context.Context, srv *http.Server) error {
	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	slog.Info("listening", "addr", srv.Addr)

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	return srv.Shutdown(ctx)
}

// cleanUp deletes expired sessions, and files that nobody can get back anymore, now and then until ctx ends.
func cleanUp(ctx context.Context, service *auth.Service, cleaner *files.Cleaner) {
	ticker := time.NewTicker(cleanupInterval)
	defer ticker.Stop()
	for {
		if err := service.DeleteExpired(ctx); err != nil && ctx.Err() == nil {
			slog.Error("clean up sessions", "err", err)
		}
		if err := cleaner.Run(ctx); err != nil && ctx.Err() == nil {
			slog.Error("clean up files", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
