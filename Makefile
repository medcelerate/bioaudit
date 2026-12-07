VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X github.com/medcelerate/bioaudit/internal/app.Version=$(VERSION)

.PHONY: build hooks test lint demo clean

build: hooks ## build bin/bioaudit (includes Go hooks from tools/*)
	go build -ldflags "$(LDFLAGS)" -o bin/bioaudit ./cmd/bioaudit

hooks: ## regenerate tools/hooks_gen.go
	go run ./tools/_gen tools

test: ## unit + end-to-end tests
	go test -race ./...

lint:
	@test -z "$$(gofmt -l .)" || (gofmt -l .; exit 1)
	go vet ./...
	go run ./cmd/bioaudit hooks --check

demo: build ## audit PyDESeq2 (needs python3)
	bin/bioaudit run pydeseq2

clean:
	rm -rf bin .bioaudit reports
