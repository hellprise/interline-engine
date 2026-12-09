// Package seedload loads seed flight schedules and initial cabin seats into PostgreSQL.
package seedload

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/hellprise/interline-engine/internal/inventory"
	"github.com/hellprise/interline-engine/internal/seed"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Result describes the outcome of Load.
type Result struct {
	Flights int
	Cabins  int
	Skipped bool
}

// Cabins derives deterministic initial seat capacities from the flight number.
func Cabins(f seed.Flight) []inventory.CabinSeats {
	return []inventory.CabinSeats{
		{Cabin: "business", Total: 8 + f.Number%17},
		{Cabin: "economy", Total: 120 + f.Number%61},
	}
}

var flightsColumns = []string{"flight_key", "airline_code", "flight_number", "dep_airport", "arr_airport", "dep_time", "arr_time"}
var cabinsColumns = []string{"flight_key", "cabin", "seats_total"}

// Load reads flights.csv from dir and copies flights and cabins in one transaction.
func Load(ctx context.Context, pool *pgxpool.Pool, dir string) (Result, error) {
	file, err := os.Open(filepath.Join(dir, "flights.csv"))
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = file.Close() }()

	flights, err := seed.ReadFlights(file)
	if err != nil {
		return Result{}, fmt.Errorf("read flights.csv: %w", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var exists bool
	// Check if flights already exist in the database to avoid duplicate entries. Since this is a static seed, a second COPY operation would fail due to primary key constraints.
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM flights)`).Scan(&exists); err != nil {
		return Result{}, fmt.Errorf("check flights exist: %w", err)
	}
	if exists {
		return Result{Skipped: true}, nil
	}

	nFlights, err := tx.CopyFrom(
		ctx,
		pgx.Identifier{"flights"},
		flightsColumns,
		pgx.CopyFromSlice(len(flights), func(i int) ([]any, error) {
			f := flights[i]
			return []any{
				f.Key(),
				f.Airline,
				f.Number,
				f.Dep,
				f.Arr,
				f.DepTime,
				f.ArrTime,
			}, nil
		}),
	)
	if err != nil {
		return Result{}, fmt.Errorf("copy flights: %w", err)
	}

	seats := make([][]any, 0, 2*len(flights))
	for _, f := range flights {
		for _, c := range Cabins(f) {
			seats = append(seats, []any{f.Key(), c.Cabin, c.Total})
		}
	}

	nCabins, err := tx.CopyFrom(
		ctx,
		pgx.Identifier{"seat_inventory"},
		cabinsColumns,
		pgx.CopyFromRows(seats))
	if err != nil {
		return Result{}, fmt.Errorf("copy seat_inventory: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Result{}, fmt.Errorf("commit: %w", err)
	}

	return Result{Flights: int(nFlights), Cabins: int(nCabins), Skipped: false}, nil
}
