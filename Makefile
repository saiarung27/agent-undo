.PHONY: build test race lint demo bench
build:
	go build -o oops ./cmd/oops
test:
	go test ./...
race:
	go test -race ./...
lint:
	golangci-lint run ./...
demo: build
	OOPS_BIN=./oops ./demo/demo.sh
bench: build
	OOPS_BIN=$(PWD)/oops ./scripts/bench.sh
