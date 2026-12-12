FROM golang:alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/cpa-billing ./cmd/cpa-billing

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata sqlite
WORKDIR /app
COPY --from=builder /out/cpa-billing /usr/local/bin/cpa-billing
ENTRYPOINT ["cpa-billing"]
CMD ["run", "--host", "0.0.0.0", "--port", "18417"]
