// Command daemon syncs a folder on this computer, and signs it in and out.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"

	"daemon/internal/config"
	"daemon/internal/session"
	"daemon/internal/syncengine"
)

const usage = `usage: daemon <command>

  login [github|google]  sign in with your browser (github if not given)
  logout                 sign this computer out
  status                 show who is signed in
  run                    watch the sync folder

RENAO_SERVER_URL is the server, http://localhost:8080 if not set.
RENAO_SYNC_FOLDER is the folder, ~/Documents/sync-folder if not set.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "daemon:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("no command\n\n" + usage)
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	client := session.New(cfg.ServerURL, session.Keychain{Account: cfg.ServerURL.String()})

	switch command := args[0]; command {
	case "login":
		provider := "github"
		if len(args) > 1 {
			provider = args[1]
		}
		if provider != "github" && provider != "google" {
			return fmt.Errorf("can't sign in with %q, only github or google", provider)
		}
		if err := client.SignIn(ctx, provider, openBrowser); err != nil {
			return err
		}
		return status(ctx, client)
	case "logout":
		if err := client.SignOut(ctx); err != nil {
			return err
		}
		fmt.Println("Signed out")
		return nil
	case "status":
		return status(ctx, client)
	case "run":
		engine, err := syncengine.New(cfg.SyncFolder)
		if err != nil {
			return err
		}
		slog.Info("starting", "server", cfg.ServerURL.String())
		return engine.Run(ctx)
	case "help", "-h", "--help":
		fmt.Println(usage)
		return nil
	default:
		return fmt.Errorf("unknown command %q\n\n%s", command, usage)
	}
}

func status(ctx context.Context, client *session.Client) error {
	user, err := client.Me(ctx)
	if errors.Is(err, session.ErrSignedOut) {
		fmt.Println("Not signed in")
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Printf("Signed in as %s (%s)\n", user.Name, user.Email)
	return nil
}

// openBrowser shows url in the browser, and prints it in case that doesn't work.
func openBrowser(url string) error {
	fmt.Printf("Sign in with your browser. If it doesn't open, go to:\n%s\n", url)
	name, args := "xdg-open", []string{url}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	}
	if err := exec.Command(name, args...).Run(); err != nil {
		slog.Warn("couldn't open the browser", "err", err)
	}
	return nil
}
