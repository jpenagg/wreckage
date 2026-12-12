<p align="center">
  <img src="assets/logo.svg" alt="wreckage logo" width="96" height="96" />
</p>

<h1 align="center">wreckage</h1>

<p align="center">
  <strong>Open-source SRE incident triage workbench for your terminal</strong><br />
  Plug-and-play observability sources · Live streaming BYO AI · Strictly read-only by default
</p>

<p align="center">
  <a href="https://github.com/jpenagg/wreckage/actions/workflows/ci.yml"><img src="https://github.com/jpenagg/wreckage/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache%202.0-7AA2F7.svg" alt="License: Apache 2.0" /></a>
  <img src="https://img.shields.io/badge/go-1.24+-7DCFFF.svg" alt="Go 1.24+" />
</p>

<p align="center">
  <img src="assets/screenshot.png" alt="wreckage TUI screenshot" width="100%" />
</p>

`wreckage` works with **zero instrumentation** on any Kubernetes cluster out of the box (just your read-only `kubeconfig`), and scales up smoothly when you plug in Prometheus, Loki, Tempo, custom plugins, or an optional in-cluster `wreckage serve` pod for 24h crash retention.

## Why wreckage?

- **Zero-instrumentation baseline:** Surfaces crashing, OOMKilled, ImagePullBackOff, Pending/Unschedulable, and liveness-probe-killed workloads with semantic `Deployment`/`StatefulSet` revision diffs, secret masking, and previous/current logs—nothing installed in your cluster required.
- **Plug-and-play & extendable (`~/.config/wreckage/config.yaml`):**
  - Built-in sources: `kubernetes`, `prometheus`, `loki`, `tempo`, and `remote` (in-cluster `wrkg serve`).
  - **Custom Plugins (`type: exec`):** Plug in Datadog, Sentry, PagerDuty, CloudWatch, or internal tools with any 20-line script speaking JSON over stdin/stdout (see `examples/plugins/sample-sentry.sh`).
  - **Graceful degradation:** Uninstrumented services still get full K8s/diff/log triage while instrumented services light up trace waterfalls and golden-signal sparklines.
- **Embedded streaming AI (BYO agent):**
  - Per-signal conversation threads inside the TUI with live token streaming.
  - Auto-detects local CLIs you already have authenticated (`claude`, `opencode`, `agy`), direct APIs (`ANTHROPIC_API_KEY`, `GEMINI_API_KEY`, `OPENAI_API_KEY`), or local `ollama`—switch live with `A`.
  - Automatically scrubs secrets (Bearer tokens, JWTs, AWS/Stripe/GitHub keys, DSN passwords) before exporting or sending context to an AI backend.
- **Read-Only (`RO`) by default + auditable elevation:**
  - Starts strictly read-only. Press `x` to inspect/copy proposed remediation commands.
  - Elevate explicitly with `Ctrl+E` (or `--allow-actions`); every execution still requires `[y/N]` confirmation and logs to `~/.local/share/wreckage/audit.log`.
- **Optional in-cluster server (`wrkg serve`):**
  - Deploy `deploy/k8s/wreckage-server.yaml` (strictly read-only RBAC) to retain ephemeral 3 AM crash snapshots before Kubernetes garbage-collects pods or expires events, reach internal ClusterIP Prometheus/Loki/Tempo without `port-forward` juggling, and connect from your laptop with `wrkg --server ...`.

## Quick Start

### Install / Build
```bash
go install github.com/jpenagg/wreckage/cmd/wrkg@latest
# or build locally:
go build -o wrkg ./cmd/wrkg
```

### 1. Try offline right now (no cluster needed)
```bash
./wrkg --demo
```

### 2. Run directly against your cluster (zero-install client mode)
```bash
./wrkg -A
./wrkg --kubeconfig ~/.kube/prod.yaml --context prod-east -n checkout
./wrkg --init-config   # generate starter ~/.config/wreckage/config.yaml
```

### 3. Optional: run the in-cluster server & connect remotely
Test locally in two terminals:
```bash
# Terminal 1: start the read-only retention server
./wrkg serve --demo --listen 127.0.0.1:8080

# Terminal 2: hook your TUI up to the server
./wrkg --server http://127.0.0.1:8080
```
Or deploy in-cluster with read-only RBAC:
```bash
kubectl apply -f deploy/k8s/wreckage-server.yaml
kubectl -n wreckage-system port-forward svc/wreckage-server 8080:8080
./wrkg --server http://127.0.0.1:8080
```

### 4. Headless / scripting modes
```bash
./wrkg --demo --list-sources
./wrkg --demo --export search-api
./wrkg --demo --export checkout-api --ask "Draft a 3-line Slack update"
```

## Keybindings

| Key | Action |
| --- | --- |
| `Space` or `:` | Open Command Palette (fuzzy-search any action) |
| `j` / `k` or `↑` / `↓` | Select signal (inbox) or scroll (evidence) |
| `J` / `K` or `PgUp` / `PgDn` | Scroll evidence without leaving inbox |
| `Tab` | Cycle focus: Signals → Evidence → AI Prompt → Signals |
| `1` – `6` | `Diff` / `Logs` / `Traces` / `Alerts` / `Timeline` / `Node` |
| `a` | Focus per-signal AI prompt (`Esc` or `Tab` returns to signals) |
| `z` / `Ctrl+A` | Zoom AI box · cycle Folded / Split / Zoomed |
| `A` / `Ctrl+P` | Connect or switch AI backend live (no restart) |
| `x` | Inspect, copy, or run proposed actions |
| `Ctrl+E` | Elevate privileges (`RO` ↔ `ELEVATED`) |
| `/` | Filter inbox (service, pod, ns, badge, source) |
| `p` / `f` | Toggle previous/current logs · errors-only filter |
| `e` | Export redacted Markdown report (clipboard + file) |
| `n` / `r` | Switch namespace · refresh all sources |
| `?` / `q` | Help overlay · Quit |

## License

Apache License 2.0 — see [LICENSE](LICENSE).
