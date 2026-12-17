.PHONY: all test vet build web check

all: check

test:
	go test -race ./...

vet:
	go vet ./...

build:
	go build ./cmd/mousagetes

web:
	cd web && npm run build

check: vet test build
