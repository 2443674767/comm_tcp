FROM golang:1.24-alpine AS build
WORKDIR /src
ARG GOPROXY=https://proxy.golang.org,direct
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /lanchat ./cmd/lanchat

FROM alpine:3.22
RUN apk add --no-cache ca-certificates && adduser -D -u 10001 chat
COPY --from=build /lanchat /lanchat
USER chat
EXPOSE 18084/tcp 18087/udp 18085/tcp
HEALTHCHECK --interval=15s --timeout=5s --start-period=10s --retries=3 CMD ["/lanchat", "healthcheck"]
ENTRYPOINT ["/lanchat"]
