# Contributing to wreckage

Contributions are welcome—whether it's a new observability source adapter, an example external plugin, diagnosis heuristics, or TUI polish.

## Development Setup

```bash
go test -race ./...
go vet ./...
go run ./cmd/wreckage --demo
```

## Architecture Overview

- `cmd/wreckage/` — CLI entrypoint (TUI, `--report`, `--ask`, and `wreckage serve` server mode)
- `internal/model/` — Shared JSON-serializable incident, alert, trace, metric, and action types
- `internal/source/` — Plug-and-play signal adapters (`kubernetes`, `prometheus`, `loki`, `tempo`, `remote`, and `exec` external plugins) + service-level correlation `Registry`
- `internal/analyze/` — Pure Kubernetes crash diagnosis, semantic PodSpec revision diffing, log classification, and timeline merging
- `internal/agent/` — Streaming AI backends (`claude-cli`, `opencode-cli`, `agy-cli`, Anthropic, Gemini, OpenAI/Ollama, offline demo)
- `internal/redact/` — Secret scrubbing for logs, Markdown exports, and AI prompt context
- `internal/safety/` — Read-Only default guard, risk classifier, confirmation-gated execution, and audit logging
- `internal/server/` — Optional in-cluster HTTP server with ephemeral crash retention
- `internal/tui/` — Bubble Tea + Lip Gloss terminal UI

## Writing an External Plugin (`type: exec`)

Any executable script or binary can plug into `wreckage` without touching Go code. It receives JSON on `stdin`:

```json
{"action": "list", "namespace": "prod"}
```

and prints JSON on `stdout`:

```json
{
  "alerts": [],
  "traces": [],
  "errorClusters": [],
  "metrics": [],
  "incidents": []
}
```

See `examples/plugins/sample-sentry.sh` for a working starter.

## Guidelines

- Keep `go vet ./...` and `go test -race ./...` green.
- Never leak secret values into diffs, logs, exports, or AI prompts—add redaction tests if you introduce new data paths.
- Keep TUI views responsive at both wide (`120x36`) and compact (`80x24`) sizes.
