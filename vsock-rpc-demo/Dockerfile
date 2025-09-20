# ---------- Build stage ----------
FROM golang:1.23.7 AS build
WORKDIR /src


COPY . .

ENV CGO_ENABLED=0 GOOS=linux GOARCH=amd64


RUN make build

# ---------- Runtime stage ----------
FROM scratch AS runtime
WORKDIR /app

COPY --from=build /src/vsock-rpc /app/vsock-rpc
COPY ./config /app/config


ENTRYPOINT ["/app/vsock-rpc", "start", "-c", "/app/config/config.yml"]
