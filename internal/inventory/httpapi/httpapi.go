// Package httpapi serves HTTP endpoints for flight seat availability.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/hellprise/interline-engine/internal/inventory"
)

// pattern from openapi engine's spec (interline-contracts/openapi/engine.yaml), how flight key should look like.
// change only with spec: so core and engine check key in the same way.
var flightKeyPattern = regexp.MustCompile(`^[A-Z0-9]{2}-[1-9][0-9]{0,3}-[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])$`)

// Must stay below core's 2s timeout (ENGINE_TIMEOUT_MS) so 504 returns before core times out.
const repoTimeout = time.Second

type api struct {
	repo inventory.Repository
}

// New returns an HTTP handler with the flight availability endpoint registered.
func New(repo inventory.Repository) http.Handler {
	a := &api{repo: repo}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/flights/{flightKey}/availability", a.getAvailability)
	return mux
}

type cabinJSON struct {
	Cabin     string `json:"cabin"`
	Available int    `json:"available"`
}

type availabilityJSON struct {
	FlightKey string      `json:"flightKey"`
	Cabins    []cabinJSON `json:"cabins"`
}

func (a *api) getAvailability(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("flightKey")
	if !flightKeyPattern.MatchString(key) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), repoTimeout)
	defer cancel()

	seats, err := a.repo.FlightSeats(ctx, key)
	if err != nil {
		writeError(w, r, err)
		return
	}

	out := availabilityJSON{FlightKey: key, Cabins: make([]cabinJSON, 0, len(seats))}
	for _, c := range seats {
		out.Cabins = append(out.Cabins, cabinJSON{Cabin: c.Cabin, Available: c.Available()})
	}

	writeJSON(w, r, out)
}

func writeJSON(w http.ResponseWriter, r *http.Request, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Error("write response", "path", r.URL.Path, "err", err)
	}
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case r.Context().Err() != nil:
		return
	case errors.Is(err, inventory.ErrFlightNotFound):
		w.WriteHeader(http.StatusNotFound)
	case errors.Is(err, context.DeadlineExceeded):
		slog.Error("repository timeout", "path", r.URL.Path, "err", err)
		w.WriteHeader(http.StatusGatewayTimeout)
	default:
		slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		w.WriteHeader(http.StatusInternalServerError)
	}
}
