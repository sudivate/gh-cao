# ADR: Azure Monitor telemetry through native OTLP and an internal collector

## Status

Proposed

## Context

The hosted Go server (`server/`) is instrumented with OpenTelemetry. Spans,
metrics, opt-in logs and Go runtime metrics are produced through
`server/internal/telemetry`, which configures vendor-neutral OTLP/HTTP
exporters from standard `OTEL_*` environment variables. A design rule keeps the
server free of Azure SDK dependencies so the same binary serves local,
container and Azure deployments.

Before this decision, the Azure Container Apps profile
(`internal/topology/assets/container-apps/main.bicep`) delivered only container
console and system logs to Log Analytics through the environment diagnostic
setting. It provisioned no Application Insights, no metrics store and no OTLP
receiver, and set no `OTEL_*` variables on the dashboard or ingestion job.
Application telemetry was therefore discarded in Azure, and topology tests
asserted that `Microsoft.Insights/components` was absent.

Operators want application traces and metrics in Application Insights and
Azure Monitor alongside platform data, without weakening the profile's
security posture:

- No ingestion secrets in reviewed policy, parameters, workflow inputs or
  container configuration.
- Managed identities with narrowly scoped roles.
- No new public endpoints.
- Fail-closed, opt-in configuration that grants no broader runtime authority.

Constraints that shaped the options:

1. **Application Insights connection-string ingestion is local
   authentication.** Disabling local authentication (Entra-only ingestion)
   rejects instrumentation-key traffic.
2. **Azure Monitor native OTLP ingestion** accepts OTLP through a data
   collection endpoint (DCE) and rule (DCR) and requires an Entra bearer token
   for the `https://monitor.azure.com` audience. Traces and logs route to Log
   Analytics (surfacing in Application Insights through a DCR reference);
   metrics route to an Azure Monitor workspace.
3. **The Container Apps managed OpenTelemetry agent** sends only traces and logs
   (not metrics) to its Application Insights destination. That destination
   requires a connection string and local authentication enabled. Its generic
   OTLP destination supports static headers only, not managed-identity
   tokens, and the agent receives OTLP over gRPC.
4. The Go server exports OTLP over HTTP only, and Microsoft publishes no Azure
   Monitor OpenTelemetry distro for Go.
5. Application Insights metric experiences expect delta temporality; the Go
   SDK exports cumulative temporality by default.

## Decision

Add an opt-in `features.telemetry: otlp` capability to the
`azure-container-apps` topology. When selected, the generated bundle deploys
`internal/topology/assets/container-apps/telemetry.bicep`:

- **Application Insights** (`kind: other`), workspace-based on the existing Log
  Analytics workspace, with `DisableLocalAuth: true`.
- **Azure Monitor workspace** for metrics.
- **Native OTLP DCE and DCR.** The DCR declares `otelTraces`, `otelLogs` and
  `otelMetrics` direct data sources. It routes traces and logs to Log Analytics
  with an Application Insights reference and metrics to the Azure Monitor
  workspace.
- **Collector identity.** A user-assigned managed identity for the collector,
  granted `AcrPull` on the selected registry and `Monitoring Metrics Publisher`
  scoped to the DCR only.
- **Internal OpenTelemetry Collector Container App** with `external: false`
  ingress on port 4318, one replica, and the operator-reviewed
  `otel/opentelemetry-collector-contrib` image pinned by ACR digest
  (`telemetryCollectorImage`, 0.148.0 or later). Its configuration:
  - OTLP/HTTP receiver
  - `memory_limiter`, `cumulativetodelta` (metrics) and `batch` processors
  - `azure_auth` extension using the managed identity
  - one `otlphttp` exporter targeting the DCE's per-signal ingestion URLs

The dashboard app and ingestion job receive `OTEL_EXPORTER_OTLP_ENDPOINT`
(`http://<collector-app>`), `OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf` and an
`OTEL_SERVICE_NAME` (`cao-dashboard`, `cao-ingest`). OTLP logs stay disabled
unless `CAO_OTEL_LOGS_ENABLED=true` is separately configured.

The topology solver enforces the boundary:

- `telemetry: otlp` is valid only for Container Apps.
- It requires an immutable ACR-digest collector image.
- It rejects a user-supplied `telemetryEnabled` and a collector image without
  the feature.

The derived `telemetry-pipeline` TOSCA node and the deployment diagram describe
the new resources.

```text
cao-dashboard / cao-ingest ── OTLP/HTTP (in-environment) ──▶ internal collector
  collector ── Entra token (managed identity) ──▶ DCE ──▶ DCR
    traces, logs ──▶ Log Analytics ──▶ Application Insights
    metrics      ──▶ Azure Monitor workspace
```

## Alternatives Considered

### Container Apps managed OpenTelemetry agent to Application Insights

Configure `appInsightsConfiguration` and `openTelemetryConfiguration` on the
environment and point workloads at the injected agent endpoint. This removes
the collector app, but:

- It sends no metrics to Application Insights.
- It requires a connection string with local authentication enabled.
- It needs the Go exporters to switch to gRPC.

Metrics would need a second path, and the profile would lose Entra-only
ingestion. Rejected.

### Managed agent with a generic OTLP destination pointing at the DCE

The generic OTLP destination supports metrics. But the DCE requires a
short-lived Entra bearer token, which static headers cannot supply.
Rejected.

### Export directly from Go to Application Insights or the DCE

Either embed a connection string (local authentication, secret-like
configuration in every workload) or acquire Entra tokens in the server with
`azidentity`. The first weakens authentication; the second adds Azure SDK
dependencies to a deliberately cloud-neutral binary and duplicates token
logic in every workload. There is also no supported Azure Monitor distro for
Go. Rejected.

### Collector sidecar in each workload

This avoids a separate app and in-environment hop. But it multiplies collector
images, identities and configuration across the dashboard and every job. Short-lived
jobs could also exit before the sidecar flushes. A single internal collector keeps one
identity and one reviewed configuration. Not chosen; it remains possible if
per-replica isolation is required.

### Third-party or Grafana backends

The repository already supports Grafana, Datadog and Sentry fan-out for gh-aw
workflows and a local LGTM stack for development. Operators asked for Azure-native
Application Insights and Azure Monitor, and declined Azure Managed Grafana for
this change. The vendor-neutral OTLP boundary keeps these options open
without code changes.

### Keep container console logs only

This is the status quo. It provides no distributed traces, dependency maps or
application metrics. Rejected as insufficient.

## Consequences

### Positive

- Application traces appear in Application Insights `requests` and
  `dependencies` with `cloud_RoleName`. Metrics (HTTP, database, Postgres
  query, Go runtime and CAO domain instruments) appear in the Azure Monitor
  workspace.
- No instrumentation keys, connection strings or ingestion secrets exist.
  Application Insights local authentication is disabled. The only ingestion
  credential is a managed-identity token scoped to one DCR.
- The Go server stays vendor-neutral. Switching backends is a collector
  configuration change, not a code change.
- Collector ingress is reachable only inside the Container Apps environment.
- The feature is opt-in and solver-validated. Profiles without it deploy no
  telemetry resources and set no OTLP endpoint.

### Negative

- **Extra component.** The profile now runs a collector app that operators
  must patch, pinned to a reviewed contrib image digest. It costs a small
  always-on replica.
- **Single point of loss.** The collector has one replica, an in-memory queue
  and no persistent buffer. Telemetry produced during collector restarts or
  DCE outages can be dropped. Application behavior is unaffected because
  exporters are non-blocking.
- **Plain HTTP inside the environment.** Ingress uses plain HTTP inside the
  environment (`allowInsecure: true`) so OTLP POSTs are not redirected. This
  relies on environment network isolation rather than transport encryption on
  that hop.
- **Public DCE endpoint.** The DCE keeps public network access enabled.
  Ingestion is authenticated by Entra and DCR RBAC, but deployments that
  require private ingestion must add Azure Monitor Private Link Scope wiring.
- **Collector version dependency.** Behavior depends on contrib components
  (`azure_auth`, `cumulativetodelta`). Collector 0.166 logs deprecation
  warnings for the `otlphttp` and `cumulativetodelta` aliases; the names are
  kept for compatibility with 0.148.
- **First-apply RBAC lag.** Fresh managed identities can fail the first apply
  because role assignments take time to propagate. A rerun succeeds.
- **Partial coverage.** The webhook gateway, collector worker, CLI relay,
  browser and gh-aw workflows do not yet reach Azure Monitor. See
  [Telemetry in Azure Monitor](../docs/telemetry-azure-monitor.md) for the
  coverage inventory and remaining gaps.

## Verification

Offline:

- Topology solver and compiled-contract tests cover feature gating, the image
  digest requirement and generated environment variables.
- Assets were regenerated with Bicep 0.49.2, and the documentation build passes.

Live, in a test subscription:

- The generated bundle deployed with collector 0.166.0.
- `azure_auth` started without export errors.
- `cao-dashboard` and `cao-ingest` spans appeared in `OTelSpans` and in
  Application Insights `requests` and `dependencies`.
- Thirteen OTLP metrics appeared in the Azure Monitor workspace.
- Application Insights local authentication remained disabled, and collector
  ingress remained internal.

Phase 2 and 3, in the same test subscription:

- `cloud_RoleInstance` was populated for both services.
- A 50% parent-based ratio sampler kept 20 of 40 requests; `itemCount`
  stayed 1, so sampled counts are not extrapolated.
- One log alert, three metric alerts and `cao-telemetry` diagnostic settings
  on PostgreSQL, Key Vault and Container Registry deployed.

### Platform health monitoring

A later revision replaced the `CAO operations` workbook and three log alerts
with a managed Prometheus rule group. Campaign and run analytics already
belong to the CAO dashboard; Azure Monitor owns platform health. The log
alerts counted sampled spans or parsed console output, so their thresholds
moved with `telemetryTraceSamplePercent`. The rules instead evaluate
unsampled metrics:

- readiness and freshness gauges (`cao_dashboard.health.*`,
  `cao_dashboard.data.age`) and an ingestion outcome counter;
- HTTP 5xx ratio and p95 latency from `http.server.request.duration`;
- Collector self-telemetry, exported through the Collector's own pipeline,
  with a bounded retry queue;
- an absence rule for when the dashboard or the telemetry path stops.

Rules use `sum_over_time` rather than `rate()` because the Collector converts
metrics to delta. A topology contract test fails when a rule names a metric
that CAO does not emit or an alert lacks a runbook section.

## Follow-up

Phase 2 (Go) and phase 3 (Azure profile) closed:

- outbound GitHub and OAuth client spans through a bounded transport, not
  `otelhttp`, because `url.full` carries repository paths and OAuth codes
- bounded `exception` events on failed spans
- `service.instance.id`, sampling, metric temporality and opt-in exponential
  histograms
- an OTLP logs switch, default off
- diagnostic settings, Prometheus SLO and health alerts with a runbook,
  Collector self-monitoring and an opt-in availability test

Not applicable:

- CLI relay telemetry: the relay has no network except its policy-controlled
  socket; host-side `cao_hostedcli.*` spans cover it.
- Webhook gateway and collector worker: the Container Apps profile does not
  deploy them. Wire OTLP when they are staged.

Open, pending decisions:

- An authenticated ingestion path for gh-aw workflow telemetry from
  GitHub-hosted runners.
- Browser telemetry, after a privacy review.