include .env.example
-include .env
export

GOLANGCI_LINT ?= $(shell go env GOPATH)/bin/golangci-lint

.PHONY: generate run build test test-unit test-integration test-push-fault lint vet migrate migrate-down migrate-status check-database-url docker-build docker-run

docker-build:
	docker build -t trip-service:lab04 .

docker-run:
	python3 deploy/run-container.py

build:
	mkdir -p bin
	go build -o bin/trip-service ./cmd/service

test:
	go test -race -tags=integration -count=2 -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -n 1

test-unit:
	go test -race -count=2 -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -n 1

test-integration:
	go test -race -tags=integration -count=2 ./internal/repository/...

test-push-fault:
	LAB05_FAULT_TEST=1 go test -race -tags=integration -count=1 -v -run '^TestLab05PushFaultExperiment$$' ./internal/gateway/push

lint:
	$(GOLANGCI_LINT) run ./...

vet:
	go vet ./...

run:
	go run ./cmd/service

generate:
	mkdir -p api internal/generated
	go tool oapi-codegen -config oapi-codegen.yaml contracts/openapi/trip-service.openapi.yaml
	protoc -I contracts/proto --plugin=protoc-gen-go=deploy/protoc-gen-go --plugin=protoc-gen-go-grpc=deploy/protoc-gen-go-grpc --go_out=internal/generated --go_opt=paths=source_relative --go_opt=Mpush/v1/push.proto=github.com/SPROG666/go-autumn-2026/internal/generated/push/v1 --go-grpc_out=internal/generated --go-grpc_opt=paths=source_relative --go-grpc_opt=Mpush/v1/push.proto=github.com/SPROG666/go-autumn-2026/internal/generated/push/v1 contracts/proto/trip/v1/trip_service.proto contracts/proto/push/v1/push.proto
	go generate ./internal/...

check-database-url:
	@test -n "$$DATABASE_URL" || { echo "DATABASE_URL is required; set it in .env or pass it to make" >&2; exit 1; }

migrate: check-database-url
	@GOOSE_DRIVER=postgres GOOSE_DBSTRING="$$DATABASE_URL" go tool goose -dir migrations up

migrate-down: check-database-url
	@GOOSE_DRIVER=postgres GOOSE_DBSTRING="$$DATABASE_URL" go tool goose -dir migrations down

migrate-status: check-database-url
	@GOOSE_DRIVER=postgres GOOSE_DBSTRING="$$DATABASE_URL" go tool goose -dir migrations status
