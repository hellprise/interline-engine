# Build stage: the Go toolchain compiles both programs.
FROM golang:1.27.5-alpine AS build
WORKDIR /src
# Modules first: this layer stays cached until go.mod or go.sum change.
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# CGO_ENABLED=0 gives static binaries: the final image has no C library.
RUN CGO_ENABLED=0 go build -o /out/ ./cmd/engine ./cmd/migrate

# Final stage: only the binaries, no Go toolchain and no shell.
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/ /usr/local/bin/
CMD ["engine"]
