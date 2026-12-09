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

### Test

Run unit tests with race detection enabled:

```bash
go test -race -count=1 ./...
```

Tests with a database need `ENGINE_DATABASE_URL`. The contract test needs `CONTRACTS_DIR`: an absolute path to a checkout of `interline-contracts`. Without these variables the tests are skipped locally.
