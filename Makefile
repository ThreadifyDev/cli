.PHONY: build build-otel test lint clean

build:
	@mkdir -p bin
	GOMAXPROCS=2 CGO_ENABLED=0 go build -p=2 -trimpath -ldflags="-s -w" -o bin/threadify ./cmd/threadify-cli
	@ln -sf threadify bin/threadify-cli

build-otel:
	@mkdir -p bin
	cd otel && GOMAXPROCS=2 CGO_ENABLED=0 go build -p=2 -trimpath -ldflags="-s -w" -o ../bin/threadify-otel ./cmd/threadify-otel

test:
	GOMAXPROCS=2 go test -race -p=2 ./... -count=1
	cd otel && GOMAXPROCS=2 go test -race -p=2 ./... -count=1
	python3 .github/scripts/test_cli_packaging.py

lint:
	golangci-lint config verify
	golangci-lint run ./...
	cd otel && golangci-lint config verify && golangci-lint run ./...

clean:
	rm -f bin/threadify bin/threadify.exe bin/threadify-cli bin/threadify-cli.exe bin/threadify-otel bin/threadify-otel.exe
