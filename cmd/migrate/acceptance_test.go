// Приёмочный тест тикета Go P2.1 «engine в compose»: cmd/migrate применяет миграции и выходит.
//
// Скопируй файл в interline-engine/cmd/migrate/. Не меняй его.
// Запуск — нужен Postgres из compose:
//
//	ENGINE_DATABASE_URL="postgres://engine:<пароль>@127.0.0.1:5433/engine?sslmode=disable" \
//	  go test ./cmd/migrate -race -count=1 -v
//
// Без ENGINE_DATABASE_URL тест с базой пропускается, два теста без базы работают всегда.
// Тест с базой — в своей схеме p21_migrate, в конце схема удаляется.
package main

import (
	"bytes"
	"context"
	"io/fs"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hellprise/interline-engine/migrations"
)

const (
	migrateSchema = "p21_migrate"
	migrateApp    = "p21_migrate_run" // application_name соединений run: по нему видно, закрыта ли база
)

func migrateEnv(vars map[string]string) func(string) string {
	return func(k string) string { return vars[k] }
}

// migrateDB готовит пустую схему migrateSchema и возвращает пул администратора и адрес базы для run.
func migrateDB(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	dsn := os.Getenv("ENGINE_DATABASE_URL")
	if dsn == "" {
		t.Skip("ENGINE_DATABASE_URL не задан: подними базу (docker compose up -d --wait engine-db) и задай переменную")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme == "" {
		t.Fatalf("ENGINE_DATABASE_URL — нужен адрес вида postgres://…: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("ENGINE_DATABASE_URL: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+migrateSchema+" CASCADE"); err != nil {
			t.Errorf("удалить схему %s: %v", migrateSchema, err)
		}
		admin.Close()
	})
	for _, sql := range []string{"DROP SCHEMA IF EXISTS " + migrateSchema + " CASCADE", "CREATE SCHEMA " + migrateSchema} {
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	q := u.Query()
	q.Set("search_path", migrateSchema)
	q.Set("application_name", migrateApp)
	u.RawQuery = q.Encode()
	return admin, u.String()
}

// sqlFiles — сколько файлов миграций вшито в migrations.FS.
func sqlFiles(t *testing.T) int {
	t.Helper()
	names, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatal("в migrations.FS нет ни одного .sql — проверь //go:embed в migrations/embed.go")
	}
	return len(names)
}

func TestAcceptanceMigrateNoURL(t *testing.T) {
	var out bytes.Buffer
	err := run(context.Background(), migrateEnv(nil), &out)
	if err == nil || !strings.Contains(err.Error(), "ENGINE_DATABASE_URL") {
		t.Fatalf("run без ENGINE_DATABASE_URL: ошибка %v, want с «ENGINE_DATABASE_URL»", err)
	}
	if out.Len() != 0 {
		t.Errorf("run напечатал %q, want ничего", out.String())
	}
}

func TestAcceptanceMigrateNoDatabase(t *testing.T) {
	// На порту 1 никто не слушает: сервер недоступен.
	dsn := "postgres://engine:x@127.0.0.1:1/engine?sslmode=disable&connect_timeout=2"
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var out bytes.Buffer
	start := time.Now()
	err := run(ctx, migrateEnv(map[string]string{"ENGINE_DATABASE_URL": dsn}), &out)
	if err == nil {
		t.Fatal("run без сервера базы: ошибки нет, want ошибку подключения")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("run думал %v, want ошибку за пару секунд", d.Round(time.Second))
	}
	if out.Len() != 0 {
		t.Errorf("run напечатал %q, want ничего: миграции не применялись", out.String())
	}
}

func TestAcceptanceMigrateUpFails(t *testing.T) {
	_, dsn := migrateDB(t)
	// Схемы p21_missing нет: база отвечает на ping, но goose не может создать свою таблицу.
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", "p21_missing")
	u.RawQuery = q.Encode()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var out bytes.Buffer
	err = run(ctx, migrateEnv(map[string]string{"ENGINE_DATABASE_URL": u.String()}), &out)
	if err == nil {
		t.Fatal("миграции не применились, а run вернул nil — ошибку Up нужно вернуть")
	}
	if out.Len() != 0 {
		t.Errorf("run напечатал %q, want ничего", out.String())
	}
}

func TestAcceptanceMigrateUp(t *testing.T) {
	admin, dsn := migrateDB(t)
	env := migrateEnv(map[string]string{"ENGINE_DATABASE_URL": dsn})
	n := sqlFiles(t)

	runOnce := func(t *testing.T, want string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		var out bytes.Buffer
		if err := run(ctx, env, &out); err != nil {
			t.Fatalf("run: %v", err)
		}
		if out.String() != want {
			t.Errorf("run напечатал %q, want %q", out.String(), want)
		}
	}

	t.Run("первый_запуск", func(t *testing.T) {
		runOnce(t, "migrations: "+strconv.Itoa(n)+" applied\n")

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		rows, err := admin.Query(ctx,
			`SELECT table_name FROM information_schema.tables WHERE table_schema = $1 ORDER BY table_name`, migrateSchema)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			got = append(got, name)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"flights", "goose_db_version", "seat_inventory"} {
			if !slices.Contains(got, want) {
				t.Errorf("таблицы в схеме %s: %v, want среди них %q", migrateSchema, got, want)
			}
		}
	})

	t.Run("второй_запуск", func(t *testing.T) {
		runOnce(t, "migrations: 0 applied\n")
	})

	t.Run("соединения_закрыты", func(t *testing.T) {
		// Соединение уходит из pg_stat_activity не мгновенно — ждём до 2 секунд.
		var open int
		deadline := time.Now().Add(2 * time.Second)
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err := admin.QueryRow(ctx,
				`SELECT count(*) FROM pg_stat_activity WHERE application_name = $1`, migrateApp).Scan(&open)
			cancel()
			if err != nil {
				t.Fatal(err)
			}
			if open == 0 || time.Now().After(deadline) {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if open != 0 {
			t.Errorf("после run открыто соединений: %d, want 0 — базу закрывает defer после sql.Open", open)
		}
	})
}
