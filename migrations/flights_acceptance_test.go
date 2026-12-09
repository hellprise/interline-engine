// Приёмочный тест тикета Go P1.9: таблица flights.
//
// Скопируй файл в interline-engine/migrations/, рядом с acceptance_test.go из P1.1. Не меняй его.
// Запуск — нужен Postgres из compose (P1.1):
//
//	ENGINE_DATABASE_URL="postgres://engine:<пароль>@127.0.0.1:5433/engine?sslmode=disable" \
//	  go test ./migrations -run Acceptance -count=1 -v
//
// Без ENGINE_DATABASE_URL тест пропускается.
// Тест работает в своей схеме p19_migrations: твои миграции, свои строки, в конце схема удаляется.
package migrations

import (
	"context"
	"errors"
	"net/url"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

const flightsSchema = "p19_migrations"

// flightsDB готовит пустую схему flightsSchema с твоими миграциями и возвращает пул, который в ней работает.
func flightsDB(t *testing.T) *pgxpool.Pool {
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
		if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+flightsSchema+" CASCADE"); err != nil {
			t.Errorf("удалить схему %s: %v", flightsSchema, err)
		}
		admin.Close()
	})
	for _, sql := range []string{"DROP SCHEMA IF EXISTS " + flightsSchema + " CASCADE", "CREATE SCHEMA " + flightsSchema} {
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	q := u.Query()
	q.Set("search_path", flightsSchema) // pgx передаёт его серверу при подключении
	u.RawQuery = q.Encode()
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, db, FS)
	if err != nil {
		t.Fatalf("goose.NewProvider: %v", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		t.Fatalf("миграции: %v", err)
	}
	return pool
}

// Столбцы flights: тип и NOT NULL.
func TestAcceptanceFlightsColumns(t *testing.T) {
	pool := flightsDB(t)
	rows, err := pool.Query(context.Background(), `SELECT column_name, data_type, is_nullable FROM information_schema.columns
		WHERE table_schema = $1 AND table_name = 'flights'`, flightsSchema)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var name, typ, nullable string
		if err := rows.Scan(&name, &typ, &nullable); err != nil {
			t.Fatal(err)
		}
		got[name] = typ + ", NULL: " + nullable
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"flight_key": "text, NULL: NO", "airline_code": "text, NULL: NO", "flight_number": "integer, NULL: NO",
		"dep_airport": "text, NULL: NO", "arr_airport": "text, NULL: NO",
		"dep_time": "timestamp with time zone, NULL: NO", "arr_time": "timestamp with time zone, NULL: NO",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("столбцы flights:\n%v\nwant:\n%v", got, want)
	}
}

// Правила flights: база сама отвергает плохую строку.
func TestAcceptanceFlightsRules(t *testing.T) {
	pool := flightsDB(t)
	insert := func(key string, airline any, number int, dep, arr string) error {
		_, err := pool.Exec(context.Background(), `INSERT INTO flights (flight_key, airline_code, flight_number, dep_airport, arr_airport, dep_time, arr_time)
			VALUES ($1, $2, $3, 'AMS', 'VIE', $4, $5)`, key, airline, number, dep, arr)
		return err
	}
	if err := insert("V8-220-2026-11-02", "V8", 220, "2026-11-02T05:14:00Z", "2026-11-02T06:16:00Z"); err != nil {
		t.Fatalf("база отвергла верную строку: %v", err)
	}
	for _, c := range []struct {
		name, key string
		airline   any
		number    int
		dep, arr  string
		code      string // SQLSTATE: 23505 — повтор ключа, 23514 — CHECK, 23502 — NOT NULL
	}{
		{"тот же ключ", "V8-220-2026-11-02", "V8", 220, "2026-11-02T05:14:00Z", "2026-11-02T06:16:00Z", "23505"},
		{"номер 0", "V8-0-2026-11-02", "V8", 0, "2026-11-02T05:14:00Z", "2026-11-02T06:16:00Z", "23514"},
		{"номер 10000", "V8-10000-2026-11-02", "V8", 10000, "2026-11-02T05:14:00Z", "2026-11-02T06:16:00Z", "23514"},
		{"прилёт раньше вылета", "V8-221-2026-11-02", "V8", 221, "2026-11-02T06:16:00Z", "2026-11-02T05:14:00Z", "23514"},
		{"прилёт в момент вылета", "V8-222-2026-11-02", "V8", 222, "2026-11-02T05:14:00Z", "2026-11-02T05:14:00Z", "23514"},
		{"без авиакомпании", "V8-223-2026-11-02", nil, 223, "2026-11-02T05:14:00Z", "2026-11-02T06:16:00Z", "23502"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := insert(c.key, c.airline, c.number, c.dep, c.arr)
			var pgErr *pgconn.PgError
			switch {
			case err == nil:
				t.Errorf("база приняла строку, want SQLSTATE %s", c.code)
			case !errors.As(err, &pgErr):
				t.Errorf("не ошибка Postgres: %v", err)
			case pgErr.Code != c.code:
				t.Errorf("SQLSTATE %s (%s), want %s", pgErr.Code, pgErr.Message, c.code)
			}
		})
	}
}
