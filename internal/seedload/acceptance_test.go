// Приёмочный тест тикета Go P1.9: загрузка seed в Postgres.
//
// Скопируй файл в interline-engine/internal/seedload/. Не меняй его.
// Запуск — нужен Postgres из compose (P1.1):
//
//	ENGINE_DATABASE_URL="postgres://engine:<пароль>@127.0.0.1:5433/engine?sslmode=disable" \
//	  go test ./internal/seedload -run Acceptance -race -count=1 -v
//
// Без ENGINE_DATABASE_URL тесты с базой пропускаются, TestAcceptanceCabins работает всегда.
// Тесты с базой — в своей схеме p19_acceptance: твои миграции, свои строки, в конце схема удаляется.
// С CONTRACTS_DIR (абсолютный путь к interline-contracts) грузится ещё и настоящий seed.
package seedload_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/hellprise/interline-engine/internal/inventory"
	"github.com/hellprise/interline-engine/internal/inventory/postgres"
	"github.com/hellprise/interline-engine/internal/seed"
	"github.com/hellprise/interline-engine/internal/seedload"
	"github.com/hellprise/interline-engine/migrations"
)

const loadSchema = "p19_acceptance"

// Три рейса для тестов. Места по правилу: 220 → 24 и 157, 136 → 8 и 134, 188 → 9 и 125.
var loadRows = []string{
	"V8-220-2026-11-02,V8,220,AMS,VIE,2026-11-02T05:14:00Z,2026-11-02T06:16:00Z",
	"K5-136-2026-11-02,K5,136,CDG,PRG,2026-11-02T05:15:00Z,2026-11-02T07:18:00Z",
	"V8-188-2026-11-03,V8,188,MAD,FRA,2026-11-03T05:16:00Z,2026-11-03T06:04:00Z",
}

// В seed мест нет: business — 8 + номер % 17, economy — 120 + номер % 61.
func TestAcceptanceCabins(t *testing.T) {
	for _, c := range []struct{ number, business, economy int }{
		{220, 24, 157}, {136, 8, 134}, {1, 9, 121}, {61, 18, 120}, {9999, 11, 176},
	} {
		f := seed.Flight{
			DepTime: time.Date(2026, 11, 2, 5, 14, 0, 0, time.UTC), ArrTime: time.Date(2026, 11, 2, 6, 16, 0, 0, time.UTC),
			Airline: "V8", Dep: "AMS", Arr: "VIE", Number: c.number,
		}
		want := []inventory.CabinSeats{{Cabin: "business", Total: c.business}, {Cabin: "economy", Total: c.economy}}
		if got := seedload.Cabins(f); !reflect.DeepEqual(got, want) {
			t.Errorf("Cabins(рейс %d) = %+v, want %+v", c.number, got, want)
		}
	}
}

// loadDB готовит пустую схему loadSchema с твоими миграциями и возвращает пул, который в ней работает.
func loadDB(t *testing.T) *pgxpool.Pool {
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
		if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+loadSchema+" CASCADE"); err != nil {
			t.Errorf("удалить схему %s: %v", loadSchema, err)
		}
		admin.Close()
	})
	for _, sql := range []string{"DROP SCHEMA IF EXISTS " + loadSchema + " CASCADE", "CREATE SCHEMA " + loadSchema} {
		if _, err := admin.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	q := u.Query()
	q.Set("search_path", loadSchema) // pgx передаёт его серверу при подключении
	q.Set("application_name", loadSchema+"_run")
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

	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if n := pool.Stat().AcquiredConns(); n > 0 {
			t.Errorf("после теста занято соединений: %d. После Begin нужен Commit или Rollback на любом выходе, иначе соединение не вернётся в пул", n)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = admin.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = $1", loadSchema+"_run")
			return // pool.Close ждал бы это соединение вечно
		}
		pool.Close()
	})
	return pool
}

// writeSeed кладёт flights.csv с этими строками во временную папку и возвращает её.
func writeSeed(t *testing.T, rows ...string) string {
	t.Helper()
	dir := t.TempDir()
	content := "flight_key,airline_code,flight_number,dep_airport,arr_airport,dep_time_utc,arr_time_utc\n" + strings.Join(rows, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "flights.csv"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func loadCount(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// loadFlights — строки flights одной строкой каждая, время в UTC.
func loadFlights(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT flight_key, airline_code, flight_number, dep_airport, arr_airport, dep_time, arr_time
		FROM flights ORDER BY flight_key`)
	if err != nil {
		t.Fatalf("flights: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key, airline, dep, arr string
		var number int
		var depTime, arrTime time.Time
		if err := rows.Scan(&key, &airline, &number, &dep, &arr, &depTime, &arrTime); err != nil {
			t.Fatalf("flights: %v", err)
		}
		out = append(out, fmt.Sprintf("%s %s %d %s→%s %s→%s", key, airline, number, dep, arr,
			depTime.UTC().Format(time.RFC3339), arrTime.UTC().Format(time.RFC3339)))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("flights: %v", err)
	}
	return out
}

// loadSeats — строки seat_inventory: «ключ класс всего/удержано».
func loadSeats(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), "SELECT flight_key, cabin, seats_total, seats_held FROM seat_inventory ORDER BY flight_key, cabin")
	if err != nil {
		t.Fatalf("seat_inventory: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key, cabin string
		var total, held int
		if err := rows.Scan(&key, &cabin, &total, &held); err != nil {
			t.Fatalf("seat_inventory: %v", err)
		}
		out = append(out, fmt.Sprintf("%s %s %d/%d", key, cabin, total, held))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("seat_inventory: %v", err)
	}
	return out
}

func TestAcceptanceLoad(t *testing.T) {
	pool := loadDB(t)
	ctx := context.Background()

	res, err := seedload.Load(ctx, pool, writeSeed(t, loadRows...))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := (seedload.Result{Flights: 3, Cabins: 6}); res != want {
		t.Errorf("Load = %+v, want %+v", res, want)
	}

	wantFlights := []string{
		"K5-136-2026-11-02 K5 136 CDG→PRG 2026-11-02T05:15:00Z→2026-11-02T07:18:00Z",
		"V8-188-2026-11-03 V8 188 MAD→FRA 2026-11-03T05:16:00Z→2026-11-03T06:04:00Z",
		"V8-220-2026-11-02 V8 220 AMS→VIE 2026-11-02T05:14:00Z→2026-11-02T06:16:00Z",
	}
	if got := loadFlights(t, pool); !slices.Equal(got, wantFlights) {
		t.Errorf("flights:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantFlights, "\n"))
	}
	wantSeats := []string{
		"K5-136-2026-11-02 business 8/0", "K5-136-2026-11-02 economy 134/0",
		"V8-188-2026-11-03 business 9/0", "V8-188-2026-11-03 economy 125/0",
		"V8-220-2026-11-02 business 24/0", "V8-220-2026-11-02 economy 157/0",
	}
	if got := loadSeats(t, pool); !slices.Equal(got, wantSeats) {
		t.Errorf("seat_inventory:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantSeats, "\n"))
	}

	got, err := postgres.NewRepository(pool).FlightSeats(ctx, "V8-220-2026-11-02")
	want := []inventory.CabinSeats{{Cabin: "business", Total: 24}, {Cabin: "economy", Total: 157}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("FlightSeats после загрузки = %+v, %v, want %+v", got, err, want)
	}
}

// Рейсы и места пишутся в одной транзакции.
// xmin — служебный столбец Postgres: номер транзакции, которая вставила строку.
func TestAcceptanceLoadOneTransaction(t *testing.T) {
	pool := loadDB(t)
	ctx := context.Background()
	if _, err := seedload.Load(ctx, pool, writeSeed(t, loadRows...)); err != nil {
		t.Fatalf("Load: %v", err)
	}
	var xids int
	if err := pool.QueryRow(ctx, `SELECT count(DISTINCT xmin::text)
		FROM (SELECT xmin FROM flights UNION ALL SELECT xmin FROM seat_inventory) AS copied`).Scan(&xids); err != nil {
		t.Fatal(err)
	}
	if xids != 1 {
		t.Errorf("рейсы и места записаны в %d транзакциях, want в одной: оба CopyFrom — через tx, а не через pool", xids)
	}
}

// Второй запуск ничего не меняет, удержанные места остаются.
func TestAcceptanceLoadTwice(t *testing.T) {
	pool := loadDB(t)
	ctx := context.Background()
	dir := writeSeed(t, loadRows...)
	if _, err := seedload.Load(ctx, pool, dir); err != nil {
		t.Fatalf("первый Load: %v", err)
	}
	if err := postgres.NewRepository(pool).Hold(ctx, "V8-220-2026-11-02", "economy", 2); err != nil {
		t.Fatalf("Hold: %v", err)
	}

	res, err := seedload.Load(ctx, pool, dir)
	if err != nil || res != (seedload.Result{Skipped: true}) {
		t.Errorf("второй Load = %+v, %v, want {Skipped:true} без ошибки", res, err)
	}
	if f, s := loadCount(t, pool, "flights"), loadCount(t, pool, "seat_inventory"); f != 3 || s != 6 {
		t.Errorf("после второго Load %d рейсов и %d мест, want 3 и 6", f, s)
	}
	if !slices.Contains(loadSeats(t, pool), "V8-220-2026-11-02 economy 157/2") {
		t.Errorf("удержанные места пропали: %v", loadSeats(t, pool))
	}
}

// Рейсы и места — одна транзакция: при ошибке в базе не остаётся ничего.
func TestAcceptanceLoadAllOrNothing(t *testing.T) {
	ctx := context.Background()
	t.Run("ключ дважды в файле", func(t *testing.T) {
		pool := loadDB(t)
		if _, err := seedload.Load(ctx, pool, writeSeed(t, loadRows[0], loadRows[1], loadRows[0])); err == nil {
			t.Fatal("V8-220-2026-11-02 в файле дважды, а Load без ошибки")
		}
		if f, s := loadCount(t, pool, "flights"), loadCount(t, pool, "seat_inventory"); f != 0 || s != 0 {
			t.Errorf("после ошибки в базе %d рейсов и %d мест, want 0 и 0", f, s)
		}
	})
	t.Run("места рейса уже есть", func(t *testing.T) {
		pool := loadDB(t)
		if _, err := pool.Exec(ctx, "INSERT INTO seat_inventory (flight_key, cabin, seats_total) VALUES ('K5-136-2026-11-02', 'economy', 10)"); err != nil {
			t.Fatal(err)
		}
		if _, err := seedload.Load(ctx, pool, writeSeed(t, loadRows...)); err == nil {
			t.Fatal("K5-136-2026-11-02 economy уже в seat_inventory, а Load без ошибки")
		}
		if f := loadCount(t, pool, "flights"); f != 0 {
			t.Errorf("места не скопировались, а рейсов в базе %d, want 0: рейсы и места — одна транзакция", f)
		}
		if s := loadCount(t, pool, "seat_inventory"); s != 1 {
			t.Errorf("в seat_inventory %d строк, want 1 — та, что была до Load", s)
		}
	})
}

// Битый или пропавший файл до базы не доходит.
func TestAcceptanceLoadBadFile(t *testing.T) {
	pool := loadDB(t)
	ctx := context.Background()

	if _, err := seedload.Load(ctx, pool, t.TempDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("папка без flights.csv → %v, want ошибка с fs.ErrNotExist внутри", err)
	}
	bad := "V8-0-2026-11-02,V8,0,AMS,VIE,2026-11-02T05:14:00Z,2026-11-02T06:16:00Z"
	if _, err := seedload.Load(ctx, pool, writeSeed(t, loadRows[0], bad)); err == nil || !strings.Contains(err.Error(), "line 3") {
		t.Errorf("номер 0 в строке 3 → %v, want ошибка с «line 3»", err)
	}
	if f, s := loadCount(t, pool, "flights"), loadCount(t, pool, "seat_inventory"); f != 0 || s != 0 {
		t.Errorf("файл битый, а в базе %d рейсов и %d мест", f, s)
	}
}

func TestAcceptanceLoadCanceled(t *testing.T) {
	pool := loadDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := seedload.Load(ctx, pool, writeSeed(t, loadRows...)); !errors.Is(err, context.Canceled) {
		t.Errorf("Load с отменённым контекстом → %v, want ошибка с context.Canceled внутри", err)
	}
	if f := loadCount(t, pool, "flights"); f != 0 {
		t.Errorf("контекст отменён, а в базе %d рейсов", f)
	}
}

// Настоящий seed из interline-contracts: все рейсы и по два класса на рейс.
func TestAcceptanceLoadRealSeed(t *testing.T) {
	contracts := os.Getenv("CONTRACTS_DIR")
	if contracts == "" {
		t.Skip("CONTRACTS_DIR не задан: нужен абсолютный путь к interline-contracts")
	}
	pool := loadDB(t)
	ctx := context.Background()
	dir := filepath.Join(contracts, "seed")
	raw, err := os.ReadFile(filepath.Join(dir, "flights.csv"))
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Count(raw, []byte("\n")) - 1

	start := time.Now()
	res, err := seedload.Load(ctx, pool, dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := (seedload.Result{Flights: lines, Cabins: 2 * lines}); res != want {
		t.Errorf("Load = %+v, want %+v", res, want)
	}
	t.Logf("seed: %d рейсов и %d мест за %s", res.Flights, res.Cabins, time.Since(start).Round(time.Millisecond))

	// Рейс — первый из файла: сид пересобирают на новые даты, поэтому ключ здесь не записан.
	flights, err := seed.ReadFlights(bytes.NewReader(raw))
	if err != nil || len(flights) == 0 {
		t.Fatalf("прочитать flights.csv: %v, рейсов %d", err, len(flights))
	}
	first := flights[0]
	got, err := postgres.NewRepository(pool).FlightSeats(ctx, first.Key())
	if want := seedload.Cabins(first); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("FlightSeats(%s) = %+v, %v, want %+v", first.Key(), got, err, want)
	}
}
