FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -trimpath -o /out/z2m-thermostat ./cmd/z2m-thermostat

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/z2m-thermostat /usr/local/bin/z2m-thermostat
ENTRYPOINT ["/usr/local/bin/z2m-thermostat"]
