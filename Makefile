BINARY_NAME=z2m-thermostat

.PHONY: build test lint docker

build:
	@go build -o bin/$(BINARY_NAME) ./cmd/$(BINARY_NAME)

test:
	@go test -race ./...

lint:
	@golangci-lint run ./...

docker:
	@docker build -t $(BINARY_NAME) .
