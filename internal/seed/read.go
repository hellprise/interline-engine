package seed

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"
)

var flightsHeader = []string{"flight_key", "airline_code", "flight_number", "dep_airport", "arr_airport", "dep_time_utc", "arr_time_utc"}

// ReadFlights reads flights from a CSV reader and fails on the first invalid row with its line number.
func ReadFlights(r io.Reader) ([]Flight, error) {
	cr := csv.NewReader(r)
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("header: %w", err)
	}
	if !slices.Equal(header, flightsHeader) {
		return nil, fmt.Errorf("header %q, want %q", header, flightsHeader)
	}

	var flights []Flight
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return flights, nil
		}
		if err != nil {
			return nil, err
		}

		line, _ := cr.FieldPos(0)
		f, err := parseFlight(rec)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		flights = append(flights, f)
	}
}

func parseFlight(rec []string) (Flight, error) {
	number, err := strconv.Atoi(rec[2])
	if err != nil || number < 1 || number > 9999 {
		return Flight{}, fmt.Errorf("flight_number %q: want 1...9999", rec[2])
	}

	dep, err := time.Parse(time.RFC3339, rec[5])
	if err != nil {
		return Flight{}, fmt.Errorf("dep_time_utc: %w", err)
	}

	arr, err := time.Parse(time.RFC3339, rec[6])
	if err != nil {
		return Flight{}, fmt.Errorf("arr_time_utc: %w", err)
	}

	if !arr.After(dep) {
		return Flight{}, fmt.Errorf("arr_time_utc %s is not after dep_time_utc %s", rec[6], rec[5])
	}

	f := Flight{
		DepTime: dep.UTC(),
		ArrTime: arr.UTC(),
		Number:  number,
		Airline: rec[1],
		Dep:     rec[3],
		Arr:     rec[4],
	}
	// Flight doesn't have a Key field, so Key() creates it from airline, flight_number and departure date.
	// Verify that the flight is saved with the same key as in the CSV file and expected by core.
	if f.Key() != rec[0] {
		return Flight{}, fmt.Errorf("flight_key %q, but the other columns give %q", rec[0], f.Key())
	}

	return f, nil
}
