GO := $(shell command -v mise >/dev/null 2>&1 && echo "mise exec -- go" || echo "go")
BINARY := ./wrkg

.PHONY: all build fmt-check vet test smoke smoke-cli smoke-server smoke-plugin validate clean

all: build

build:
	$(GO) build -o $(BINARY) ./cmd/wrkg

fmt-check:
	@UNFORMATTED=$$($(GO)fmt -l . 2>/dev/null || gofmt -l .); \
	if [ -n "$$UNFORMATTED" ]; then \
		echo "Unformatted Go files:"; echo "$$UNFORMATTED"; exit 1; \
	fi

vet:
	$(GO) vet ./...

test:
	$(GO) test -race -v ./...

smoke-cli: build
	$(BINARY) --version
	$(BINARY) --demo --list-sources
	$(BINARY) --demo --list-sources --json | grep -q '"safetyMode": "RO"'
	$(BINARY) --demo --json | grep -q '"checkout-api"'
	$(BINARY) --demo --export checkout-api --json | grep -q '"OOMKilled"'
	$(BINARY) --demo --export checkout-api | grep -q "Memory limit lowered"
	$(BINARY) --demo --export search-api --ask "explain the trace bottleneck" | grep -q "opensearch"

smoke-plugin:
	echo '{"action":"list"}' | ./examples/plugins/sample-sentry.sh | grep -q "SentryUnhandledExceptionSpike"

smoke-server: build
	@set -e; \
	LOG=$$(mktemp); \
	$(BINARY) serve --demo --listen 127.0.0.1:18091 --token validate-tok >"$$LOG" 2>&1 & \
	PID=$$!; \
	trap "kill $$PID 2>/dev/null || true; rm -f \"$$LOG\"" EXIT; \
	sleep 0.5; \
	curl -fsS http://127.0.0.1:18091/healthz | grep -q '"status":"ok"'; \
	$(BINARY) --server http://127.0.0.1:18091 --server-token validate-tok --list-sources | grep -q "healthy (6 items)"

smoke: smoke-cli smoke-plugin smoke-server

validate: fmt-check vet test smoke

clean:
	rm -f $(BINARY) wreckage-report-*.md
