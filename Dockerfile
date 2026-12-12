FROM golang:1.24 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o /out/wrkg ./cmd/wrkg

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/wrkg /usr/local/bin/wrkg
EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/wrkg", "serve"]
