// Приёмочный тест тикета Go P1.9: run грузит seed до того, как откроет порт.
//
// Скопируй файл в interline-engine/cmd/engine/, рядом с acceptance_test.go из P1.2. Не меняй его.
// Запуск — нужен Postgres из compose (P1.1):
//
//	ENGINE_DATABASE_URL="postgres://engine:<пароль>@127.0.0.1:5433/engine?sslmode=disable" \
//	  go test ./cmd/engine -run AcceptanceSeed -race -count=1 -v
//
// Без ENGINE_DATABASE_URL тесты пропускаются.
// Тесты — в своей схеме p19_engine: твои миграции, в конце схема удаляется.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/hellprise/interline-engine/migrations"
)

const seedSchema = "p19_engine"

// seedDB готовит пустую схему seedSchema с твоими миграциями и возвращает адрес базы для run.
func seedDB(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("ENGINE_DATABASE_URL")
	if dsn == "" {
		t.Skip("ENGINE_DATABASE_URL не задан: подними базу (docker compose up -d) и задай переменную")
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
		if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+seedSchema+" CASCADE"); err != nil {
			t.Errorf("удалить схему %s: %v", seedSchema, err)
		}
		admin.Close()
	})
	for _, sql := range []string{"DROP SCHEMA IF EXISTS " + seedSchema + " CASCADE", "CREATE SCHEMA " + seedSchema} {
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	q := u.Query()
	q.Set("search_path", seedSchema)
	u.RawQuery = q.Encode()
	migPool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer migPool.Close()
	db := stdlib.OpenDBFromPool(migPool)
	defer func() { _ = db.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, migrations.FS)
	if err != nil {
		t.Fatalf("goose.NewProvider: %v", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("миграции: %v", err)
	}
	return u.String()
}

// seedFile кладёт flights.csv с двумя рейсами во временную папку и возвращает её.
func seedFile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	content := "flight_key,airline_code,flight_number,dep_airport,arr_airport,dep_time_utc,arr_time_utc\n" +
		"V8-220-2026-11-02,V8,220,AMS,VIE,2026-11-02T05:14:00Z,2026-11-02T06:16:00Z\n" +
		"K5-136-2026-11-02,K5,136,CDG,PRG,2026-11-02T05:15:00Z,2026-11-02T07:18:00Z\n"
	if err := os.WriteFile(filepath.Join(dir, "flights.csv"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// seedStart запускает run с ENGINE_SEED_DIR и ждёт две строки: про seed и «listening on …».
func seedStart(t *testing.T, dsn, dir string) (acceptServer, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	pr, pw := io.Pipe()
	s := acceptServer{stop: cancel, done: make(chan error, 1)}
	getenv := acceptEnv(map[string]string{"ENGINE_ADDR": "127.0.0.1:0", "ENGINE_DATABASE_URL": dsn, "ENGINE_SEED_DIR": dir})
	go func() {
		err := run(ctx, getenv, pw)
		s.done <- err
		_ = pw.CloseWithError(fmt.Errorf("run вернулся: %v", err))
	}()
	lines := make(chan string, 2)
	go func() {
		r := bufio.NewReader(pr)
		for range 2 {
			line, err := r.ReadString('\n')
			if err != nil {
				lines <- "ошибка чтения: " + err.Error()
				return
			}
			lines <- line
		}
		_, _ = io.Copy(io.Discard, r)
	}()

	var got []string
	deadline := time.After(10 * time.Second)
	for len(got) < 2 {
		select {
		case line := <-lines:
			got = append(got, line)
			if strings.HasPrefix(line, "ошибка чтения") {
				t.Fatalf("run напечатал %q, want две строки: про seed и «listening on …»", got)
			}
		case <-deadline:
			t.Fatalf("за 10 секунд run напечатал %q, want две строки: про seed и «listening on …»", got)
		}
	}
	m := regexp.MustCompile(`^listening on (127\.0\.0\.1:\d+)\n$`).FindStringSubmatch(got[1])
	if m == nil {
		t.Fatalf("строки %q: вторая — не «listening on 127.0.0.1:<порт>». Seed грузится до Listen", got)
	}
	s.addr = m[1]
	return s, strings.TrimSuffix(got[0], "\n")
}

// Первый запуск грузит seed и отвечает из него, второй — пропускает загрузку.
func TestAcceptanceSeedAtStart(t *testing.T) {
	dsn := seedDB(t)
	dir := seedFile(t)

	s, line := seedStart(t, dsn, dir)
	if line != "seed: 2 flights, 4 cabins" {
		t.Errorf("первая строка %q, want «seed: 2 flights, 4 cabins»", line)
	}
	status, body := acceptGet(t, s.addr, "/v1/flights/V8-220-2026-11-02/availability")
	want := `{"flightKey":"V8-220-2026-11-02","cabins":[{"cabin":"business","available":24},{"cabin":"economy","available":157}]}`
	var got, exp any
	_ = json.Unmarshal([]byte(body), &got)
	_ = json.Unmarshal([]byte(want), &exp)
	if status != http.StatusOK || !reflect.DeepEqual(got, exp) {
		t.Errorf("рейс из seed → %d %s, want 200 %s", status, strings.TrimSpace(body), want)
	}
	s.stop()
	s.waitStop(t)

	s, line = seedStart(t, dsn, dir)
	if line != "seed: already loaded" {
		t.Errorf("второй запуск: первая строка %q, want «seed: already loaded»", line)
	}
	s.stop()
	s.waitStop(t)
}

// Seed не загрузился — run возвращает ошибку и порт не открывает.
func TestAcceptanceSeedBadDir(t *testing.T) {
	dsn := seedDB(t)
	dir := t.TempDir() // папка есть, flights.csv в ней нет
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel) // если run всё же открыл порт — остановится после теста
	var out strings.Builder
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, acceptEnv(map[string]string{"ENGINE_ADDR": "127.0.0.1:0", "ENGINE_DATABASE_URL": dsn, "ENGINE_SEED_DIR": dir}), &out)
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "seed") || !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("ENGINE_SEED_DIR без flights.csv → %v, want ошибка со словом seed и fs.ErrNotExist внутри", err)
		}
		if strings.Contains(out.String(), "listening") {
			t.Errorf("seed не загрузился, а run открыл порт: %q", out.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("seed не загрузился, а run не вернулся за 10 секунд: порт открыт?")
	}
}
