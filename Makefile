.PHONY: check verify secrets test build dev e2e hooks

# A proxy that refuses, loopback excepted: a test that forgets to replace a host fails instead of reaching it.
OFFLINE = HTTPS_PROXY=http://127.0.0.1:9 HTTP_PROXY=http://127.0.0.1:9 NO_PROXY=127.0.0.1,localhost NODE_USE_ENV_PROXY=1

# The secret scan of all history, then the other checks.
check: secrets verify

# Formatting, vet, lint and tests: what the hook runs, beside its scan of what is pushed.
verify:
	@out="$$(git ls-files -z '*.go' | xargs -0 gofmt -l)" || exit 1; \
	test -z "$$out" || { echo "run gofmt on:"; echo "$$out"; exit 1; }
	go vet ./...
	golangci-lint run ./...
	$(MAKE) test

secrets:
	scripts/hooks/scan

# The page's tests are named file by file: newer Node takes no directory.
test:
	go mod download
	$(OFFLINE) go test -p 4 ./...
	$(OFFLINE) node --test internal/site/jstest/*.*js

build:
	CGO_ENABLED=0 go build -trimpath -o bin/browser-mcp ./cmd/browser-mcp

dev:
	sh e2e/dev.sh

e2e:
	go test -count=1 -timeout 30m -tags e2e ./e2e/

# Installs the pre-push hook in this clone, unless a hook of that name is already there.
hooks:
	@hook="$$(git rev-parse --git-path hooks/pre-push)"; \
	if [ -e "$$hook" ] || [ -L "$$hook" ]; then \
		echo "$$hook exists; remove it and run make hooks again, or call scripts/hooks/installed from it"; exit 1; \
	fi; \
	mkdir -p "$$(dirname "$$hook")" && cp scripts/hooks/installed "$$hook" && echo "installed $$hook"
