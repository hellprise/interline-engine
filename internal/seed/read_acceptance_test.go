// Приёмочный тест тикета Go P1.9: чтение flights.csv.
//
// Скопируй файл в interline-engine/internal/seed/. Не меняй его.
// База не нужна:
//
//	go test ./internal/seed -run AcceptanceRead -race -count=1 -v
//
// С CONTRACTS_DIR (абсолютный путь к interline-contracts) читается ещё и настоящий seed.
package seed_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hellprise/interline-engine/internal/seed"
)

const readHeader = "flight_key,airline_code,flight_number,dep_airport,arr_airport,dep_time_utc,arr_time_utc\n"

// readString — рейс одной строкой: так разница видна сразу.
func readString(f seed.Flight) string {
	return fmt.Sprintf("%s %s %d %s→%s %s→%s", f.Key(), f.Airline, f.Number, f.Dep, f.Arr,
		f.DepTime.Format(time.RFC3339), f.ArrTime.Format(time.RFC3339))
}

func TestAcceptanceReadFlights(t *testing.T) {
	in := readHeader +
		"V8-220-2026-11-02,V8,220,AMS,VIE,2026-11-02T05:14:00Z,2026-11-02T06:16:00Z\n" +
		"K5-9999-2026-11-02,K5,9999,CDG,PRG,2026-11-02T23:50:00Z,2026-11-03T01:05:00Z\n"
	got, err := seed.ReadFlights(strings.NewReader(in))
	if err != nil {
		t.Fatalf("ReadFlights: %v", err)
	}
	want := []string{
		"V8-220-2026-11-02 V8 220 AMS→VIE 2026-11-02T05:14:00Z→2026-11-02T06:16:00Z",
		"K5-9999-2026-11-02 K5 9999 CDG→PRG 2026-11-02T23:50:00Z→2026-11-03T01:05:00Z",
	}
	if len(got) != len(want) {
		t.Fatalf("прочитано %d рейсов, want %d", len(got), len(want))
	}
	for i, f := range got {
		if s := readString(f); s != want[i] {
			t.Errorf("рейс %d: %s, want %s", i, s, want[i])
		}
		if f.DepTime.Location() != time.UTC || f.ArrTime.Location() != time.UTC {
			t.Errorf("рейс %d: время не в UTC: %v, %v", i, f.DepTime.Location(), f.ArrTime.Location())
		}
	}

	got, err = seed.ReadFlights(strings.NewReader(readHeader))
	if err != nil || len(got) != 0 {
		t.Errorf("только заголовок → %d рейсов, %v, want 0 рейсов без ошибки", len(got), err)
	}
}

// Что пишет WriteCSV, то и читает ReadFlights.
func TestAcceptanceReadFlightsRoundTrip(t *testing.T) {
	data, err := seed.Generate(seed.Config{Start: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC), Seed: 42, Days: 2})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	dir := t.TempDir()
	if err := seed.WriteCSV(dir, data); err != nil {
		t.Fatalf("WriteCSV: %v", err)
	}
	file, err := os.Open(filepath.Join(dir, "flights.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	got, err := seed.ReadFlights(file)
	if err != nil {
		t.Fatalf("ReadFlights на файле WriteCSV: %v", err)
	}

	var want, have []string
	for _, f := range data.Flights {
		want = append(want, readString(f))
	}
	for _, f := range got {
		have = append(have, readString(f))
	}
	slices.Sort(want)
	slices.Sort(have)
	if !slices.Equal(have, want) {
		t.Errorf("прочитано %d рейсов, записано %d, или рейсы разные", len(have), len(want))
	}
}

func TestAcceptanceReadFlightsErrors(t *testing.T) {
	good := "V8-220-2026-11-02,V8,220,AMS,VIE,2026-11-02T05:14:00Z,2026-11-02T06:16:00Z\n"
	cases := []struct {
		name, in, want string // want — что должно быть в тексте ошибки
	}{
		{"пустой файл", "", "header"},
		{"столбцы в другом порядке", "airline_code,flight_key,flight_number,dep_airport,arr_airport,dep_time_utc,arr_time_utc\n" + good, "header"},
		{"нет столбца", readHeader + good + "V8-221-2026-11-02,V8,221,AMS,VIE,2026-11-02T07:00:00Z\n", "line 3"},
		{"номер не число", readHeader + "V8-22x-2026-11-02,V8,22x,AMS,VIE,2026-11-02T05:14:00Z,2026-11-02T06:16:00Z\n", "line 2"},
		{"номер 0", readHeader + good + "V8-0-2026-11-02,V8,0,AMS,VIE,2026-11-02T05:14:00Z,2026-11-02T06:16:00Z\n", "line 3"},
		{"номер 10000", readHeader + "V8-10000-2026-11-02,V8,10000,AMS,VIE,2026-11-02T05:14:00Z,2026-11-02T06:16:00Z\n", "line 2"},
		{"время не RFC 3339", readHeader + "V8-220-2026-11-02,V8,220,AMS,VIE,2026-11-02 05:14,2026-11-02T06:16:00Z\n", "line 2"},
		{"прилёт раньше вылета", readHeader + "V8-220-2026-11-02,V8,220,AMS,VIE,2026-11-02T06:16:00Z,2026-11-02T05:14:00Z\n", "line 2"},
		{"прилёт в момент вылета", readHeader + "V8-220-2026-11-02,V8,220,AMS,VIE,2026-11-02T05:14:00Z,2026-11-02T05:14:00Z\n", "line 2"},
		{"в ключе другой номер", readHeader + "V8-221-2026-11-02,V8,220,AMS,VIE,2026-11-02T05:14:00Z,2026-11-02T06:16:00Z\n", "line 2"},
		{"в ключе другая дата", readHeader + "V8-220-2026-11-03,V8,220,AMS,VIE,2026-11-02T05:14:00Z,2026-11-02T06:16:00Z\n", "line 2"},
		{"в ключе другая авиакомпания", readHeader + "K5-220-2026-11-02,V8,220,AMS,VIE,2026-11-02T05:14:00Z,2026-11-02T06:16:00Z\n", "line 2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := seed.ReadFlights(strings.NewReader(c.in))
			if err == nil {
				t.Fatalf("ошибки нет, прочитано рейсов: %d", len(got))
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("ошибка %q, want с %q", err, c.want)
			}
		})
	}
}

// Настоящий seed из interline-contracts: каждая строка файла — один рейс.
func TestAcceptanceReadFlightsRealSeed(t *testing.T) {
	dir := os.Getenv("CONTRACTS_DIR")
	if dir == "" {
		t.Skip("CONTRACTS_DIR не задан: нужен абсолютный путь к interline-contracts")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "seed", "flights.csv"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := seed.ReadFlights(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("ReadFlights на seed/flights.csv: %v", err)
	}
	if want := bytes.Count(raw, []byte("\n")) - 1; len(got) != want {
		t.Errorf("прочитано %d рейсов, а строк в файле без заголовка — %d", len(got), want)
	}
	t.Logf("seed/flights.csv: %d рейсов", len(got))
}
