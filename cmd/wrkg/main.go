package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/jpenagg/wreckage/internal/agent"
	"github.com/jpenagg/wreckage/internal/config"
	"github.com/jpenagg/wreckage/internal/export"
	"github.com/jpenagg/wreckage/internal/k8s"
	"github.com/jpenagg/wreckage/internal/model"
	"github.com/jpenagg/wreckage/internal/safety"
	"github.com/jpenagg/wreckage/internal/server"
	"github.com/jpenagg/wreckage/internal/source"
	"github.com/jpenagg/wreckage/internal/tui"
)

var version = "dev"

func resolvedVersion() string {
	if version != "" && version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "serve" {
		runServe(os.Args[2:])
		return
	}

	var (
		demo          bool
		configPath    string
		initConfig    bool
		kubeconfig    string
		kubeContext   string
		namespace     string
		allNamespaces bool
		serverURL     string
		serverToken   string
		agentProvider string
		agentModel    string
		allowActions  bool
		reportMode    bool
		jsonMode      bool
		exportService string
		askPrompt     string
		listSources   bool
		showVersion   bool
		watchInterval time.Duration
	)

	flag.BoolVar(&demo, "demo", false, "Run with multi-source offline demo scenarios (K8s, Prometheus, Loki, Tempo, Sentry plugin)")
	flag.StringVar(&configPath, "config", "", "Path to config YAML (defaults to ~/.config/wreckage/config.yaml)")
	flag.BoolVar(&initConfig, "init-config", false, "Write starter config to ~/.config/wreckage/config.yaml and exit")
	flag.StringVar(&kubeconfig, "kubeconfig", "", "Path to kubeconfig file (defaults to KUBECONFIG / ~/.kube/config)")
	flag.StringVar(&kubeContext, "context", "", "Kubernetes context to use")
	flag.StringVar(&namespace, "n", "", "Namespace to inspect (shorthand)")
	flag.StringVar(&namespace, "namespace", "", "Namespace to inspect")
	flag.BoolVar(&allNamespaces, "A", false, "Inspect all namespaces (shorthand)")
	flag.BoolVar(&allNamespaces, "all-namespaces", false, "Inspect all namespaces")
	flag.StringVar(&serverURL, "server", "", "Connect to an optional in-cluster `wrkg serve` URL (e.g. http://127.0.0.1:8080)")
	flag.StringVar(&serverToken, "server-token", os.Getenv("WRECKAGE_SERVER_TOKEN"), "Bearer token for --server authentication")
	flag.StringVar(&agentProvider, "agent", "", "AI agent provider (auto, anthropic, gemini, openai, ollama, claude-cli, opencode-cli, agy-cli, demo)")
	flag.StringVar(&agentModel, "model", "", "Override AI model name")
	flag.BoolVar(&allowActions, "allow-actions", false, "Start in ELEVATED mode (default is strictly READ-ONLY)")
	flag.BoolVar(&reportMode, "report", false, "Print Markdown triage reports to stdout and exit (non-interactive)")
	flag.BoolVar(&jsonMode, "json", false, "Print secret-redacted JSON triage output to stdout and exit (agent/script friendly)")
	flag.StringVar(&exportService, "export", "", "Print triage report for a matching service/pod and exit (Markdown, or JSON with --json)")
	flag.StringVar(&askPrompt, "ask", "", "Ask the configured AI agent a one-shot question against the top/matching incident and exit")
	flag.BoolVar(&listSources, "list-sources", false, "List configured sources and active agent backend, then exit")
	flag.BoolVar(&showVersion, "version", false, "Print version and exit")
	flag.DurationVar(&watchInterval, "watch", 10*time.Second, "TUI auto-refresh interval for live clusters (0 disables auto-refresh)")
	flag.Parse()

	if showVersion {
		fmt.Printf("wrkg (wreckage) %s\n", resolvedVersion())
		return
	}

	if initConfig {
		target := configPath
		if target == "" {
			target = config.DefaultPath()
		}
		if _, err := os.Stat(target); err == nil {
			fmt.Fprintf(os.Stderr, "Config already exists at %s (remove or pass --config <new-path>)\n", target)
			os.Exit(1)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "Failed creating config dir: %v\n", err)
			os.Exit(1)
		}
		if err := os.WriteFile(target, []byte(config.SampleYAML()), 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "Failed writing config: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Wrote starter config to %s\n", target)
		return
	}

	cfg, _, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Config error: %v\n", err)
		os.Exit(1)
	}
	if agentProvider != "" {
		cfg.Agent.Provider = agentProvider
	}
	if agentModel != "" {
		cfg.Agent.Model = agentModel
	}
	if allowActions {
		cfg.Safety.AllowActions = true
	}

	agentBackend := agent.Resolve(cfg.Agent, demo)
	guard := safety.NewGuard(cfg.Safety.AllowActions, cfg.Safety.AuditLogPath)
	guard.SetDemoDryRun(demo)

	var reg *source.Registry
	switch {
	case serverURL != "":
		headers := map[string]string{}
		if serverToken != "" {
			headers["Authorization"] = "Bearer " + serverToken
		}
		rs := source.NewRemoteSource(config.SourceConfig{
			Name:    "wreckage-server",
			Type:    "remote",
			URL:     serverURL,
			Headers: headers,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		info := rs.ContextInfo(ctx)
		cancel()
		if allNamespaces {
			namespace = ""
		}
		reg = source.NewRegistry(info, rs)

	case demo:
		if allNamespaces {
			namespace = ""
		}
		reg = source.NewDemoRegistry(namespace)

	default:
		reg, err = source.BuildFromConfig(cfg, k8s.ClientOptions{
			Kubeconfig:    kubeconfig,
			Context:       kubeContext,
			Namespace:     namespace,
			AllNamespaces: allNamespaces,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error initializing sources: %v\n\n", err)
			fmt.Fprintf(os.Stderr, "Tips:\n")
			fmt.Fprintf(os.Stderr, "  • Run `wrkg --demo` to explore multi-source triage & the embedded AI agent offline.\n")
			fmt.Fprintf(os.Stderr, "  • Run `wrkg --server http://127.0.0.1:8080` to connect to an in-cluster wreckage server.\n")
			fmt.Fprintf(os.Stderr, "  • Run `wrkg --init-config` to configure Prometheus, Loki, Tempo, or custom plugins.\n")
			os.Exit(1)
		}
		if !allNamespaces && namespace == "" {
			namespace = reg.ContextInfo().Namespace
		}
	}

	if listSources {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		snap, _ := reg.Collect(ctx, namespace)
		if jsonMode {
			raw, _ := json.MarshalIndent(map[string]any{
				"agentBackend": agentBackend.Name(),
				"safetyMode":   guard.Mode(),
				"cluster":      reg.ContextInfo(),
				"sources":      snap.Statuses,
			}, "", "  ")
			fmt.Println(string(raw))
			return
		}
		fmt.Printf("Agent backend: %s\n", agentBackend.Name())
		fmt.Printf("Safety mode:   %s\n", guard.Mode())
		fmt.Println("Sources:")
		for _, st := range snap.Statuses {
			state := "disabled"
			if st.Enabled && st.Healthy {
				state = fmt.Sprintf("healthy (%d items)", st.ItemCount)
			} else if st.Enabled {
				state = "error: " + st.Message
			}
			fmt.Printf("  - %-16s [%-10s] %s\n", st.Name, st.Type, state)
		}
		return
	}

	if askPrompt != "" {
		if err := runOneShotAsk(reg, agentBackend, guard, namespace, exportService, askPrompt); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if reportMode || jsonMode || exportService != "" {
		if err := runNonInteractiveReport(reg, namespace, exportService, jsonMode); err != nil {
			fmt.Fprintf(os.Stderr, "Error generating report: %v\n", err)
			os.Exit(1)
		}
		return
	}

	app := tui.New(reg, agentBackend, cfg.Agent, guard, namespace)
	if !demo && watchInterval > 0 {
		app.SetWatchInterval(watchInterval)
	}
	prog := tea.NewProgram(app, tea.WithAltScreen(), tea.WithMouseCellMotion())
	if _, err := prog.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "TUI error: %v\n", err)
		os.Exit(1)
	}
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	var (
		demo          bool
		configPath    string
		kubeconfig    string
		kubeContext   string
		namespace     string
		allNamespaces bool
		listenAddr    string
		pollInterval  time.Duration
		retention     time.Duration
		token         string
	)
	fs.BoolVar(&demo, "demo", false, "Serve offline demo scenarios for testing remote TUI connections")
	fs.StringVar(&configPath, "config", "", "Path to config YAML")
	fs.StringVar(&kubeconfig, "kubeconfig", "", "Path to kubeconfig file")
	fs.StringVar(&kubeContext, "context", "", "Kubernetes context to use")
	fs.StringVar(&namespace, "n", "", "Restrict polling to one namespace (default: all namespaces)")
	fs.BoolVar(&allNamespaces, "A", true, "Poll all namespaces")
	fs.StringVar(&listenAddr, "listen", ":8080", "HTTP listen address")
	fs.DurationVar(&pollInterval, "poll", 15*time.Second, "Background source poll interval")
	fs.DurationVar(&retention, "retention", 24*time.Hour, "How long to retain vanished/GC'd crash snapshots in memory")
	fs.StringVar(&token, "token", os.Getenv("WRECKAGE_SERVER_TOKEN"), "Optional Bearer token required on /api/v1/* endpoints")
	_ = fs.Parse(args)

	if namespace != "" {
		allNamespaces = false
	}

	var (
		reg *source.Registry
		err error
	)
	if demo {
		reg = source.NewDemoRegistry(namespace)
	} else {
		cfg, _, cfgErr := config.Load(configPath)
		if cfgErr != nil {
			fmt.Fprintf(os.Stderr, "Config error: %v\n", cfgErr)
			os.Exit(1)
		}
		reg, err = source.BuildFromConfig(cfg, k8s.ClientOptions{
			Kubeconfig:    kubeconfig,
			Context:       kubeContext,
			Namespace:     namespace,
			AllNamespaces: allNamespaces,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error initializing sources: %v\n", err)
			os.Exit(1)
		}
	}

	srv := server.New(reg, server.Options{
		ListenAddr:   listenAddr,
		Namespace:    namespace,
		PollInterval: pollInterval,
		Retention:    retention,
		Token:        token,
		Version:      resolvedVersion(),
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	authState := "open (bind to localhost or use kubectl port-forward)"
	if token != "" {
		authState = "bearer token required"
	}
	fmt.Printf("wreckage server %s listening on %s (poll=%s, retention=%s, auth=%s)\n",
		resolvedVersion(), listenAddr, pollInterval, retention, authState)

	if err := srv.Run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "Server error: %v\n", err)
		os.Exit(1)
	}
}

func runNonInteractiveReport(reg *source.Registry, namespace, filter string, asJSON bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	snap, err := reg.Collect(ctx, namespace)
	if err != nil && len(snap.Incidents) == 0 {
		return err
	}

	var matched []model.Incident
	for _, inc := range snap.Incidents {
		if filter != "" &&
			!strings.Contains(strings.ToLower(inc.CanonicalService()), strings.ToLower(filter)) &&
			!strings.Contains(strings.ToLower(inc.PodName), strings.ToLower(filter)) {
			continue
		}
		matched = append(matched, inc)
	}

	if filter != "" && len(matched) == 0 {
		return fmt.Errorf("no incident matched %q", filter)
	}

	if asJSON {
		out, err := export.RenderJSON(reg.ContextInfo(), snap.FetchedAt, snap.Statuses, matched)
		if err != nil {
			return err
		}
		fmt.Print(out)
		return nil
	}

	if len(matched) == 0 {
		fmt.Println("No critical signals found.")
		return nil
	}

	cluster := reg.ContextInfo()
	for i, inc := range matched {
		if i > 0 {
			fmt.Println("---")
			fmt.Println()
		}
		fmt.Print(export.RenderMarkdown(inc, cluster))
	}
	return nil
}

func runOneShotAsk(reg *source.Registry, backend agent.Backend, guard *safety.Guard, namespace, filter, prompt string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	snap, err := reg.Collect(ctx, namespace)
	if err != nil && len(snap.Incidents) == 0 {
		return err
	}
	if len(snap.Incidents) == 0 {
		return fmt.Errorf("no critical signals found to analyze")
	}

	target := snap.Incidents[0]
	if filter != "" {
		found := false
		for _, inc := range snap.Incidents {
			if strings.Contains(strings.ToLower(inc.CanonicalService()), strings.ToLower(filter)) ||
				strings.Contains(strings.ToLower(inc.PodName), strings.ToLower(filter)) {
				target = inc
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("no incident matched %q", filter)
		}
	}

	resp, err := backend.Ask(ctx, agent.Request{
		Incident:      target,
		Cluster:       reg.ContextInfo(),
		Prompt:        prompt,
		PrivilegeMode: guard.Mode(),
	})
	if err != nil {
		return err
	}

	fmt.Printf("[%s · %s/%s]\n\n%s\n", resp.Backend, target.Namespace, target.CanonicalService(), resp.Text)
	return nil
}
