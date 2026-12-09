-- +goose Up
CREATE TABLE flights (
  flight_key TEXT PRIMARY KEY,
  airline_code TEXT NOT NULL,
  flight_number INT NOT NULL,
  dep_airport TEXT NOT NULL,
  arr_airport TEXT NOT NULL,
  dep_time TIMESTAMPTZ NOT NULL,
  arr_time TIMESTAMPTZ NOT NULL,
  CONSTRAINT flights_number_range CHECK (
    flight_number BETWEEN 1 AND 9999
  ),
  CONSTRAINT flights_arrival_after_departure CHECK (arr_time > dep_time)
);
-- +goose Down
DROP TABLE flights;