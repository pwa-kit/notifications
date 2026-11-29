# syntax=docker/dockerfile:1
FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
COPY pkg/grpc-api/go.mod ./pkg/grpc-api/go.mod
COPY pkg/rest-api/go.mod ./pkg/rest-api/go.mod
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/notifications ./cmd/notifications \
    && mkdir /out/data

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/notifications /usr/local/bin/notifications
COPY --chown=65532:65532 --from=build /out/data /data
VOLUME ["/data"]
USER 65532:65532
EXPOSE 8080 9090
ENTRYPOINT ["notifications"]
CMD ["-config", "/etc/notifications/config.yaml"]
