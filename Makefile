.PHONY: build build-otel test lint clean sync-skills

ENGINE_SKILLS_SRC ?= ../threadify-go/skills

sync-skills:
	@test -d "$(ENGINE_SKILLS_SRC)/rulebook-design" || (echo "Missing $(ENGINE_SKILLS_SRC)" >&2; exit 1)
	@find skills -mindepth 1 -maxdepth 1 -type d -exec rm -rf {} +
	@for d in "$(ENGINE_SKILLS_SRC)"/*/; do name=$$(basename "$$d"); cp -R "$$d" "skills/$$name"; done
	@echo "✓ Synced canonical skills from $(ENGINE_SKILLS_SRC)"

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
