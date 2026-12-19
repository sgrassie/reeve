.PHONY: all test vet build web schema check

all: check

test:
	go test -race ./...

vet:
	go vet ./...

build:
	go build ./cmd/reeve

schema:
	REEVE_UPDATE_SCHEMA=1 go test ./internal/api -run TestGeneratedSchemaFilesAreUpToDate

web:
	cd web && npm run build

check: vet test build
