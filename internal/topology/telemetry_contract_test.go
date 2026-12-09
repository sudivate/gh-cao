package topology

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Series and labels supplied by instrumentation libraries rather than CAO
// source: otelhttp emits HTTP server semantic conventions and the Collector
// emits its own otelcol_* self-telemetry.
var libraryTelemetryNames = map[string]bool{
	"http.server.request.duration":               true,
	"http.response.status_code":                  true,
	"otelcol_exporter_queue_size":                true,
	"otelcol_exporter_queue_capacity":            true,
	"otelcol_exporter_send_failed_spans":         true,
	"otelcol_exporter_send_failed_metric_points": true,
	"otelcol_exporter_send_failed_log_records":   true,
}

// TestTelemetryAlertContract keeps SLO rules aligned with instrumentation and
// the runbook: an alert naming a series that CAO never emits would silently
// never fire.
func TestTelemetryAlertContract(t *testing.T) {
	template, err := assets.ReadFile("assets/container-apps/telemetry.bicep")
	if err != nil {
		t.Fatal(err)
	}
	alerts := regexp.MustCompile(`alert: '([a-z0-9-]+)'`).FindAllSubmatch(template, -1)
	if len(alerts) == 0 {
		t.Fatal("no SLO alerts declared")
	}
	expressions := regexp.MustCompile(`expression: '([^\n]+)'`).FindAllSubmatch(template, -1)
	if len(expressions) != len(alerts) {
		t.Fatalf("alerts=%d expressions=%d", len(alerts), len(expressions))
	}
	sources := serverSources(t)
	quoted := regexp.MustCompile(`"([A-Za-z_][A-Za-z0-9_.]*)"`)
	for _, expression := range expressions {
		// Managed Prometheus rejects metric-name regexes, and OTLP histograms are native, without le buckets.
		for _, unsupported := range []string{"__name__=~", "by (le)"} {
			if strings.Contains(string(expression[1]), unsupported) {
				t.Errorf("SLO expression %q uses %q, which Azure Monitor managed Prometheus cannot evaluate", expression[1], unsupported)
			}
		}
		for _, name := range quoted.FindAllSubmatch(expression[1], -1) {
			identifier := string(name[1])
			if libraryTelemetryNames[identifier] || strings.Contains(sources, `"`+identifier+`"`) {
				continue
			}
			t.Errorf("SLO expression references %q, which no CAO source or allowlisted library emits", identifier)
		}
	}
	runbook, err := os.ReadFile(filepath.Join("..", "..", "docs", "telemetry-azure-monitor.md"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"postgres-cpu", "postgres-storage", "collector-restarts", "availability", "failed-dependencies"}
	for _, alert := range alerts {
		names = append(names, string(alert[1]))
	}
	for _, name := range names {
		if !regexp.MustCompile(`(?m)^### ` + regexp.QuoteMeta(name) + `\r?$`).Match(runbook) {
			t.Errorf("runbook has no section for alert %s", name)
		}
	}
}

func serverSources(t *testing.T) string {
	t.Helper()
	var builder strings.Builder
	root := filepath.Join("..", "..", "server", "internal")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		content, err := os.ReadFile(path)
		builder.Write(content)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return builder.String()
}
