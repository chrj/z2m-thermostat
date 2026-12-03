# The build stage runs on the platform of the build host and cross-compiles
# for the target platform. This needs no emulation of the target.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
ARG TARGETOS TARGETARCH TARGETVARIANT
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
# GOARM takes the number of the arm variant, for example 7 for linux/arm/v7.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" \
    -o /out/z2m-thermostat ./cmd/z2m-thermostat

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/z2m-thermostat /usr/local/bin/z2m-thermostat
ENTRYPOINT ["/usr/local/bin/z2m-thermostat"]
