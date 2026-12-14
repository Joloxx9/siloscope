FROM golang:1.24-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY static ./static
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/silo-monitor .
RUN mkdir -p /out/data

FROM alpine:3.22 AS certificates
RUN apk add --no-cache ca-certificates

FROM scratch
COPY --from=certificates /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/silo-monitor /silo-monitor
COPY --from=build /out/data /data

# Runs as root, like the other containers on a typical Unraid host, so a
# bind-mounted appdata folder works whoever owns it.
ENV ACTIVITY_DATA_DIR=/data/activity
ENV DATABASE_PATH=/data/siloscope.db
ENV REPLACEMENT_DATA_DIR=/data/replacements
EXPOSE 8080
ENTRYPOINT ["/silo-monitor"]