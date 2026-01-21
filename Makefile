.PHONY: all build test clean proto certs lint

# Go parameters
GOCMD=go
GOBUILD=$(GOCMD) build
GOTEST=$(GOCMD) test
GOGET=$(GOCMD) get
GOMOD=$(GOCMD) mod
GOFMT=$(GOCMD) fmt

# Binary names
SERVER_BINARY=server
CLIENT_BINARY=jobctl

# Directories
CMD_DIR=./cmd
PKG_DIR=./pkg
INTERNAL_DIR=./internal
CERTS_DIR=./certs
PROTO_DIR=./api
BUILD_DIR=./bin

all: proto build

build: build-server build-client

build-server:
	@echo "Building server..."
	@mkdir -p $(BUILD_DIR)
	$(GOBUILD) -o $(BUILD_DIR)/$(SERVER_BINARY) $(CMD_DIR)/server

build-client:
	@echo "Building client..."
	@mkdir -p $(BUILD_DIR)
	$(GOBUILD) -o $(BUILD_DIR)/$(CLIENT_BINARY) $(CMD_DIR)/jobctl

proto:
	@echo "Generating protobuf code..."
	@mkdir -p $(PKG_DIR)/proto
	protoc --go_out=$(PKG_DIR)/proto --go_opt=paths=source_relative \
		--go-grpc_out=$(PKG_DIR)/proto --go-grpc_opt=paths=source_relative \
		-I$(PROTO_DIR) \
		-I/usr/local/include \
		$(PROTO_DIR)/jobworker.proto

test:
	@echo "Running tests..."
	$(GOTEST) -v -race ./...

test-cover:
	@echo "Running tests with coverage..."
	$(GOTEST) -v -race -coverprofile=coverage.out ./...
	$(GOCMD) tool cover -html=coverage.out -o coverage.html

lint:
	@echo "Running linter..."
	golangci-lint run ./...

fmt:
	@echo "Formatting code..."
	$(GOFMT) ./...

clean:
	@echo "Cleaning..."
	rm -rf $(BUILD_DIR)
	rm -f coverage.out coverage.html

certs:
	@echo "Generating certificates..."
	./scripts/gen-certs.sh

deps:
	@echo "Installing dependencies..."
	$(GOMOD) download
	$(GOMOD) tidy

# Install protobuf tools (run once)
install-tools:
	@echo "Installing protobuf tools..."
	go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest

# Run server (development)
run-server: certs build-server
	$(BUILD_DIR)/$(SERVER_BINARY) -cert $(CERTS_DIR)/server.crt -key $(CERTS_DIR)/server.key -ca $(CERTS_DIR)/ca.crt

# Run client example (development)
run-client-start: build-client
	$(BUILD_DIR)/$(CLIENT_BINARY) --cert $(CERTS_DIR)/admin.crt --key $(CERTS_DIR)/admin.key --ca $(CERTS_DIR)/ca.crt start echo hello world

help:
	@echo "Available targets:"
	@echo "  all          - Build everything (proto + binaries)"
	@echo "  build        - Build server and client binaries"
	@echo "  proto        - Generate protobuf code"
	@echo "  test         - Run tests"
	@echo "  test-cover   - Run tests with coverage report"
	@echo "  lint         - Run linter"
	@echo "  fmt          - Format code"
	@echo "  clean        - Remove build artifacts"
	@echo "  certs        - Generate test certificates"
	@echo "  deps         - Download and tidy dependencies"
	@echo "  install-tools- Install protobuf code generators"
