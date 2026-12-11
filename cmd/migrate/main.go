package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/hellprise/interline-engine/migrations"
)

const pingTimeout = 5 * time.Second

func main() {
	if err := run(context.Background(), os.Getenv, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, getenv func(string) string, out io.Writer) error {
	dsn := getenv("ENGINE_DATABASE_URL")
	if dsn == "" {
		return errors.New("ENGINE_DATABASE_URL is not set")
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer func() { _ = db.Close() }()

	timeoutCtx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	// sql.Open is lazy, so PingContext fails fast on bad credentials or an unreachable DB within pingTimeout before goose runs.
	if err := db.PingContext(timeoutCtx); err != nil {
		return fmt.Errorf("ping: %w", err)
	}

	p, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		return fmt.Errorf("provider: %w", err)
	}

	applied, err := p.Up(ctx)
	if err != nil {
		return fmt.Errorf("up: %w", err)
	}

	if _, err = fmt.Fprintf(out, "migrations: %d applied\n", len(applied)); err != nil {
		return fmt.Errorf("write output: %w", err)
	}

	return nil
}
