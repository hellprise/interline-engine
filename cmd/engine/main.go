package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/hellprise/interline-engine/internal/inventory/httpapi"
	"github.com/hellprise/interline-engine/internal/inventory/postgres"
	"github.com/hellprise/interline-engine/internal/seedload"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	if err := run(context.Background(), os.Getenv, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "engine:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, getenv func(string) string, out io.Writer) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	dsn := getenv("ENGINE_DATABASE_URL")
	if dsn == "" {
		return errors.New("ENGINE_DATABASE_URL is not set")
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("pool: %w", err)
	}
	defer pool.Close()

	pingCtx, pingCtxCancel := context.WithTimeout(ctx, 5*time.Second)
	defer pingCtxCancel()
	// Ping before Listen as pgxpool.New is lazy, so we need to check the database before opening the port
	if err := pool.Ping(pingCtx); err != nil {
		return fmt.Errorf("ping pool: %w", err)
	}

	// Seed loads before Listen as port opens when flights are already in db and core won't get 404 on each flight from seed.
	if dir := getenv("ENGINE_SEED_DIR"); dir != "" {
		if err := loadSeed(ctx, pool, dir, out); err != nil {
			return err
		}
	}

	handler := httpapi.New(postgres.NewRepository(pool))
	addr := getenv("ENGINE_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	if _, err := fmt.Fprintf(out, "listening on %s\n", ln.Addr()); err != nil {
		_ = ln.Close()
		return err
	}

	return serve(ctx, newServer(handler), ln)
}

// newServer configures HTTP timeouts explicitly because zero values disable them.
func newServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

// serve runs srv on ln until ctx is canceled, then waits up to 5 seconds for in-flight requests to finish.
func serve(ctx context.Context, srv *http.Server, ln net.Listener) error {
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(ln) }()

	select {
	case err := <-failed:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	// ctx is already canceled on shutdown; Shutdown needs a live context with its own deadline.
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(stopCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-failed; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}

func loadSeed(ctx context.Context, pool *pgxpool.Pool, dir string, out io.Writer) error {
	r, err := seedload.Load(ctx, pool, dir)
	if err != nil {
		return fmt.Errorf("seed: %w", err)
	}

	line := fmt.Sprintf("seed: %d flights, %d cabins\n", r.Flights, r.Cabins)

	if r.Skipped {
		line = "seed: already loaded\n"
	}

	_, err = io.WriteString(out, line)
	return err
}
