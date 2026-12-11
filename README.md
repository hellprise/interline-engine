# interline-engine

[![CI](https://github.com/hellprise/interline-engine/actions/workflows/ci.yml/badge.svg)](https://github.com/hellprise/interline-engine/actions/workflows/ci.yml)

Go search and booking engine for the Interline flight aggregator.

## Getting Started

### Local database

Install `goose` CLI (once):

```bash
go install github.com/pressly/goose/v3/cmd/goose@v3.28.0
```

From scratch:

```bash
cp .env.example .env # set GOOSE_DB_PASSWORD in .env
docker compose up -d --wait
goose up
```

### Build

```bash
go build ./...
```

### Run

Start the database and apply migrations as above, then:

```bash
export ENGINE_DATABASE_URL="postgres://engine:<password>@127.0.0.1:5433/engine?sslmode=disable"
go run ./cmd/engine
```

The server listens on `127.0.0.1:8080`. Set `ENGINE_ADDR` to change the address.

To load the seed schedule at startup, set the `ENGINE_SEED_DIR` variable to the path to the `seed` folder in the `interline-contracts` directory:

```bash
export ENGINE_SEED_DIR="$HOME/web/big-projects/interline/interline-contracts/seed"
go run ./cmd/engine
```

The engine copies `flights.csv` into `flights` and gives every flight two cabins in `seat_inventory`: `business` and `economy`. The load runs once: if `flights` already has rows, the engine prints `seed: already loaded` and starts. Without `ENGINE_SEED_DIR` nothing is loaded.

### Run in Docker Compose

Compose runs the whole engine: the database, the migrations and the server. Create `.env` from `.env.example` and set `GOOSE_DB_PASSWORD` in it, then start everything:

```bash
docker compose up -d --build --wait
```

`--wait` returns once the engine container is running. The engine then loads the seed and opens the port. When `docker compose logs engine` shows `listening on [::]:8080`, it answers:

```bash
curl -i http://127.0.0.1:8080/v1/flights/V8-220-2026-11-02/availability
```

The services start in order: `engine-db`, then `migrate`, which applies the migrations and exits, then `engine`. The engine loads the seed from `../interline-contracts/seed`. Set `CONTRACTS_DIR` to use another checkout of `interline-contracts`.

The port is published on `127.0.0.1` only: the engine has no authentication yet.

`docker compose down` stops everything and keeps the data. `docker compose down -v` also deletes the database volume.

### Test

Run unit tests with race detection enabled:

```bash
go test -race -count=1 ./...
```

Tests with a database need `ENGINE_DATABASE_URL`. The contract test needs `CONTRACTS_DIR`: an absolute path to a checkout of `interline-contracts`. Without these variables the tests are skipped locally.
