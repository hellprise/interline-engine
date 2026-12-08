package httpapi_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/pb33f/libopenapi"
	validator "github.com/pb33f/libopenapi-validator"

	"github.com/hellprise/interline-engine/internal/inventory"
	"github.com/hellprise/interline-engine/internal/inventory/httpapi"
)

type fakeRepo struct {
	seats []inventory.CabinSeats
	err   error
}

func (f fakeRepo) FlightSeats(context.Context, string) ([]inventory.CabinSeats, error) {
	return f.seats, f.err
}

func (f fakeRepo) Hold(context.Context, string, string, int) error {
	return errors.New("not used")
}

func specValidator(t *testing.T) validator.Validator {
	t.Helper()
	dir := os.Getenv("CONTRACTS_DIR")
	if dir == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CONTRACTS_DIR is not set")
		}

		t.Skip("CONTRACTS_DIR is not set: point it to a checkout of interline-contracts")

	}

	spec, err := os.ReadFile(filepath.Join(dir, "openapi", "engine.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := libopenapi.NewDocument(spec)
	if err != nil {
		t.Fatal(err)
	}
	v, errs := validator.NewValidator(doc)
	if len(errs) > 0 {
		t.Fatal(errs)
	}

	return v
}

func TestContractResponses(t *testing.T) {
	v := specValidator(t)

	seats := []inventory.CabinSeats{
		{Cabin: "business", Total: 20, Held: 0},
		{Cabin: "economy", Total: 150, Held: 148},
		{Cabin: "first", Total: 4, Held: 4},
	}

	cases := []struct {
		name   string
		key    string
		repo   fakeRepo
		status int
	}{
		{"three cabins", "V8-220-2026-11-02", fakeRepo{seats: seats}, http.StatusOK},
		{"no cabins", "V8-220-2026-11-02", fakeRepo{}, http.StatusOK},
		{"bad key", "v8-220-2026-11-02", fakeRepo{}, http.StatusBadRequest},
		{"unknown flight", "ZZ-999-2026-11-02", fakeRepo{err: inventory.ErrFlightNotFound}, http.StatusNotFound},
		{"database down", "V8-220-2026-11-02", fakeRepo{err: errors.New("database down")}, http.StatusInternalServerError},
		{"database timeout", "V8-220-2026-11-02", fakeRepo{err: context.DeadlineExceeded}, http.StatusGatewayTimeout},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/flights/"+tc.key+"/availability", nil)
			rec := httptest.NewRecorder()
			httpapi.New(tc.repo).ServeHTTP(rec, req)

			res := rec.Result()
			if res.StatusCode != tc.status {
				t.Fatalf("status %d, want %d", res.StatusCode, tc.status)
			}
			if ok, errs := v.ValidateHttpResponse(req, res); !ok {
				for _, err := range errs {
					t.Error(err)
				}
			}
		})
	}
}

func TestContractFlightKey(t *testing.T) {
	v := specValidator(t)
	h := httpapi.New(fakeRepo{})

	keys := []string{
		"V8-220-2026-11-02",
		"ZZ-9999-2026-12-31",
		"v8-220-2026-11-02",
		"V8-0220-2026-11-02",
		"V8-220-2026-13-02",
		"V8-220-2026-11-02x",
		"xV8-220-2026-11-02",
	}

	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/flights/"+key+"/availability", nil)
			specOK, _ := v.ValidateHttpRequest(req) // spec: does the key match the pattern
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if handlerOK := rec.Code != http.StatusBadRequest; handlerOK != specOK {
				t.Errorf("spec accepts: %t, handler answers %d", specOK, rec.Code)
			}
		})
	}
}
