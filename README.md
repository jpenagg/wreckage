<p align="center">
  <img src="assets/logo.svg" alt="wreckage logo" width="96" height="96" />
</p>

<h1 align="center">wreckage</h1>

<p align="center">
  <strong>Read-only SRE incident triage workbench for your terminal</strong><br />
  Correlates Kubernetes crashes, ReplicaSet diffs, logs, alerts, and traces on one screen — with optional BYO streaming AI and 20-line plugins.
</p>

<p align="center">
  <a href="https://github.com/jpenagg/wreckage/actions/workflows/ci.yml"><img src="https://github.com/jpenagg/wreckage/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>
  <a href="https://github.com/jpenagg/wreckage/releases"><img src="https://img.shields.io/github/v/release/jpenagg/wreckage?color=7AA2F7" alt="Release" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache%202.0-7AA2F7.svg" alt="License: Apache 2.0" /></a>
  <img src="https://img.shields.io/badge/go-1.26+-7DCFFF.svg" alt="Go 1.26+" />
</p>

<p align="center">
  <img src="assets/wrkg-demo.png" alt="wreckage TUI screenshot" width="100%" />
</p>

## What it does

During an incident, `k9s` and `kubectl` make you hop across Pods, Events, `--previous` logs, ReplicaSets, Nodes, Prometheus, and Tempo just to answer *"what broke and what changed?"*

`wrkg` puts the correlated answer on one screen—starting with **zero cluster installation** and **zero app instrumentation** (just your read-only `kubeconfig`), and scaling up when you plug in Prometheus, Loki, Tempo, custom `exec` plugins, or an optional in-cluster `wrkg serve` pod.

### 15-Second Walkthrough

<p align="center">
  <img src="assets/wrkg-demo.gif" alt="wrkg 15-second walkthrough" width="100%" />
</p>

### How is this different from `k9s`?

| | `k9s` | `wreckage` |
| --- | --- | --- |
| Primary job | Cluster resource browser & editor | Automated incident triage lens |
| Signal scope | Kubernetes objects | K8s + Prometheus + Loki + Tempo + custom plugins |
| Revision diffing | Manual YAML comparison | Automatic `Deployment`/`StatefulSet` diff with suspect highlighting & secret masking |
| Exit 137 | Raw termination reason | Distinguishes **cgroup OOMKill** vs. **Liveness Probe SIGKILL** |
| Safety model | Full kubeconfig permissions | Strictly **Read-Only (`RO`)** by default; opt-in confirmation-gated elevation + audit log |

## Architecture

```text
  Client-Only (default, zero install)                 Optional In-Cluster Server (wrkg serve)
  ───────────────────────────────────                 ───────────────────────────────────────
  wrkg -A                                             deploy/k8s/wreckage-server.yaml (RO RBAC)
   ├── K8s API (Pods, Events, RS diffs, Logs, Nodes)   ├── Continuous polling + 24h crash retention
   ├── Optional: Prometheus / Loki / Tempo             ├── Internal ClusterIP Prom / Loki / Tempo
   ├── Optional: 20-line JSON exec plugins             ├── Secret scrubbing on ingest
   ├── Secret scrubber + Markdown exporter             └── Read-only HTTP API (/api/v1/*)
   └── Local BYO streaming AI (claude/opencode/agy/API)      ▲
                                                             └── wrkg --server http://127.0.0.1:8080
```

## Quick Start

### Install

**Homebrew (macOS & Linux):**
```bash
brew install jpenagg/tap/wrkg
```

**Go:**
```bash
go install github.com/jpenagg/wreckage/cmd/wrkg@latest
```

**Pre-built binaries:** download directly from [**GitHub Releases**](https://github.com/jpenagg/wreckage/releases), or build from source:

```bash
git clone https://github.com/jpenagg/wreckage.git
cd wreckage
make build
```

### 1. Try offline in 10 seconds (no cluster needed)
```bash
./wrkg --demo
```
Includes 6 realistic scenarios: an OOMKill caused by a lowered memory limit, a sneaky Exit-137 Liveness Probe kill, a CrashLoopBackOff Go panic, an ImagePullBackOff, a Pending/Unschedulable pod, and a **non-crashing** OpenSearch latency spike surfaced purely via Prometheus + Tempo + Sentry plugin.

### 2. Run against your real cluster (zero-install, read-only)
```bash
./wrkg -A
./wrkg --kubeconfig ~/.kube/prod.yaml --context prod-east -n checkout
./wrkg --init-config   # generate starter ~/.config/wreckage/config.yaml
```

### 3. Live-test against a real local `kind` cluster
```bash
kind create cluster --name wrkg-dev
./examples/kind-chaos/apply.sh   # deploys real OOMKill, ProbeKill, CrashLoop, ImagePull, Pending + healthy control
./wrkg -n wrkg-chaos
```

### 4. Optional: in-cluster retention server (`wrkg serve`)
Keep 3 AM crashes before Kubernetes expires Events (1h) or rotates `--previous` logs, and reach cluster-internal Prometheus/Loki/Tempo without `port-forward` juggling:

```bash
# Local smoke test in two terminals:
./wrkg serve --demo --listen 127.0.0.1:8080
./wrkg --server http://127.0.0.1:8080

# Or deploy in-cluster with strictly read-only RBAC:
kubectl apply -f deploy/k8s/wreckage-server.yaml
kubectl -n wreckage-system port-forward svc/wreckage-server 8080:8080
./wrkg --server http://127.0.0.1:8080
```

### 5. Non-interactive / agent & scripting modes
```bash
./wrkg --demo --list-sources
./wrkg --demo --json                             # full secret-redacted JSON snapshot
./wrkg --demo --export checkout-api --json       # single service JSON crash bundle
./wrkg --demo --export checkout-api              # single service Markdown triage report
./wrkg --demo --export search-api --ask "explain the trace bottleneck"
```

## Plug-and-Play Sources & 20-Line Plugins

Enable built-in sources (`kubernetes`, `prometheus`, `loki`, `tempo`, `remote`) or plug in **any** vendor (Datadog, Sentry, PagerDuty, CloudWatch, internal tools) in `~/.config/wreckage/config.yaml` with `type: exec`:

```yaml
sources:
  - name: sentry-plugin
    type: exec
    enabled: true
    command: ./examples/plugins/sample-sentry.sh
```

Plugins receive `{"action":"list"|"enrich","namespace":"...","service":"..."}` on `stdin` and return JSON (`incidents`, `alerts`, `traces`, `errorClusters`, `metrics`) on `stdout`. Uninstrumented workloads degrade gracefully—tabs dim cleanly when no trace or alert source matches.

## Embedded BYO Streaming AI

- Press **`a`** on any signal to ask follow-up questions with that signal's redacted evidence automatically attached (isolated thread per signal).
- Press **`A`** (or `Ctrl+P`) to connect or switch backends live with zero restart:
  - **Local CLI agents (zero extra API keys):** `claude`, `opencode`, `agy` (live streaming via `stream-json` / `--format json` / stdout pipe).
  - **Direct HTTP APIs (SSE streaming):** Anthropic (`ANTHROPIC_API_KEY`), Gemini (`GEMINI_API_KEY`), OpenAI (`OPENAI_API_KEY`), or local Ollama.
  - **Offline demo AI:** built-in context-aware responder for `--demo`.

## Security & Privacy

- **Strictly Read-Only (`RO`) by default:** Proposed commands in `[x] Actions` can be inspected and copied (`c`), never executed.
- **Explicit Elevation (`Ctrl+E` or `--allow-actions`):** Even in `ELEVATED` mode, every command displays a risk tier (`LOW` / `MEDIUM` / `HIGH`), requires final `[y/N]` approval, and appends a JSONL entry to `~/.local/share/wreckage/audit.log`. In `--demo`, elevated runs always simulate safely as `[DEMO DRY-RUN]`.
- **Automatic Secret Redaction:** Env diffs mask `SecretKeyRef` and secret-looking keys; all Markdown exports, server snapshots, and AI prompt payloads pass through `internal/redact` to scrub Bearer tokens, JWTs, AWS/Stripe/GitHub keys, DSN credentials, and `password=`/`token=` pairs.

## Keybindings

| Key | Action |
| --- | --- |
| `Space` or `:` | Open Command Palette (fuzzy-search any action) |
| `j` / `k` or `↑` / `↓` | Select signal (inbox) or scroll (evidence) |
| `J` / `K` or `PgUp` / `PgDn` | Scroll evidence without leaving inbox |
| `Tab` / `Shift+Tab` | Cycle focus forward / backward across visible panes (`Signals ↔ Evidence`, plus `AI` when open) |
| `1` – `6` | `Diff` / `Logs` / `Traces` / `Alerts` / `Timeline` / `Node` |
| `a` | Open / focus the on-demand AI drawer (`Esc` closes back to 2-pane Evidence, `Ctrl+X` cancels) |
| `z` | Toggle split vs. full-height when AI drawer is open |
| `A` / `Ctrl+P` | Connect or switch AI backend live (no restart) |
| `x` | Inspect, copy, or run context-pinned proposed actions |
| `Ctrl+E` | Elevate privileges (`RO` ↔ `ELEVATED`) |
| `/` | Filter inbox (or search log lines when on Logs tab) |
| `p` / `c` / `f` / `w` | Toggle previous/current logs · switch container · errors-only · wrap lines |
| `e` | Export redacted Markdown report (clipboard + file) |
| `n` / `r` / `R` | Switch namespace · refresh now · toggle auto-refresh (`--watch`) |
| `?` / `q` | Help overlay · Quit |

## Contributing & Validation

See [CONTRIBUTING.md](CONTRIBUTING.md). Run the full local validation suite (formatting, `go vet`, race detector tests across all 9 packages, CLI/plugin/server E2E smoke tests):

```bash
make validate
```

## License

Apache License 2.0 — see [LICENSE](LICENSE).
