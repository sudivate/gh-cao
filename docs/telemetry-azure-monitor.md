---
title: Telemetry coverage in Azure Monitor
description: What CAO telemetry reaches Application Insights and Azure Monitor today, what is emitted but not yet deployed, and what still needs to be captured.
---

This page inventories CAO application and platform telemetry for the Azure
Container Apps profile with `features.telemetry: otlp`. It separates three
states:

- **Verified in Azure**: observed in Application Insights, Log Analytics or the
  Azure Monitor workspace from a real deployment.
- **Emitted, not verified**: instrumented in Go and exported when the code
  path runs, but either not deployed by the Azure profile or not exercised
  during verification.
- **Gap**: not captured anywhere today.

See [Deploying the dashboard to Azure](/deployment-azure/) for enabling the
pipeline and [Deployment topology](/deployment-topology/) for the generated
resources. The design rationale and rejected alternatives (including the
Container Apps managed OpenTelemetry agent) are recorded in the
[Azure Monitor telemetry ADR](https://github.com/githubnext/gh-cao/blob/main/adr/azure-monitor-otlp-telemetry.md).

## Pipeline

```text
cao-dashboard (Container App) ┐
cao-ingest (Container Apps job)┼─ OTLP/HTTP ─▶ internal OTel Collector ─ azure_auth (managed identity) ─▶ DCE/DCR
                               ┘                                                          │
                                       traces, logs ─▶ Log Analytics (OTelSpans, OTelLogs, OTelResources)
                                                         └─▶ Application Insights (requests, dependencies, traces)
                                       metrics ─────▶ Azure Monitor workspace (Prometheus)
```

- The Go server uses vendor-neutral OpenTelemetry exporters
  (`server/internal/telemetry`); it links no Azure SDK and holds no
  instrumentation key or connection string.
- The collector converts cumulative metrics to delta and signs requests with
  its own user-assigned identity, scoped to Monitoring Metrics Publisher on the
  data collection rule.
- Container console and system logs continue to flow to Log Analytics through
  the Container Apps environment diagnostic setting
  (`ContainerAppConsoleLogs`, `ContainerAppSystemLogs`). They are not
  OpenTelemetry signals.

## Configuration surface

| Setting | Effect | Azure profile value |
|---------|--------|---------------------|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Shared OTLP/HTTP endpoint for all signals | Internal collector URL |
| `OTEL_EXPORTER_OTLP_{TRACES,METRICS,LOGS}_ENDPOINT` | Per-signal override | Not set |
| `OTEL_SERVICE_NAME` | `service.name` / App Insights `cloud_RoleName` | `cao-dashboard`, `cao-ingest` |
| `OTEL_RESOURCE_ATTRIBUTES` | Extra resource attributes | Not set |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | SDK sampler and ratio | `parentbased_traceidratio`; ratio from `telemetryTraceSamplePercent` (default 100) |
| `OTEL_EXPORTER_OTLP_METRICS_TEMPORALITY_PREFERENCE` | `cumulative`, `delta` or `lowmemory` | `telemetryMetricsTemporality` (default `cumulative`) |
| `OTEL_EXPORTER_OTLP_METRICS_DEFAULT_HISTOGRAM_AGGREGATION` | `base2_exponential_bucket_histogram` opts into exponential histograms | Not set (explicit buckets) |
| `CAO_OTEL_LOGS_ENABLED` | Enables OTLP log export | `telemetryLogsEnabled` (default `false`) |
| `CONTAINER_APP_REPLICA_NAME`, `HOSTNAME` | `service.instance.id` / `cloud_RoleInstance` | Set by Container Apps |
| `OTEL_SDK_DISABLED` | Disables every exporter | Not set |

## Captured today

### Verified in Azure

These signals were observed end to end in a test subscription.

| Source | Signal | Name | Where it lands |
|--------|--------|------|----------------|
| `cao-dashboard` | Server spans (otelhttp) | `GET /api/health`, `GET /*` and other routes | App Insights `requests`; `OTelSpans` |
| `cao-dashboard` | Client spans | `cao_dashboard.postgres.query` | App Insights `dependencies` |
| `cao-ingest` | Internal span | `cao_dashboard.ingest.run` (revision, source count) | `OTelSpans` |
| `cao-ingest` | Client spans | `cao_dashboard.postgres.query` | App Insights `dependencies` |
| Both | Resource | `service.name`, `service.version`, `service.instance.id`, SDK attributes | `OTelResources`, `cloud_RoleName`, `cloud_RoleInstance` |
| `cao-dashboard` | Sampling | `parentbased_traceidratio` at 50% kept 20 of 40 requests | App Insights `requests` |
| Azure resources | Diagnostic settings | PostgreSQL `allLogs`, Key Vault `audit`, Container Registry `allLogs` | Log Analytics workspace |
| Both | Metrics | `http.server.request.duration`, `http.server.request.body.size`, `http.server.response.body.size` | Azure Monitor workspace |
| Both | Metrics | `db.client.operation.duration`, `cao_dashboard.postgres.query.count`, `cao_dashboard.postgres.query.duration` | Azure Monitor workspace |
| Both | Metrics | Go runtime (`go.memory.*`, `go.goroutine.count`, `go.processor.limit`, GC) | Azure Monitor workspace |

### Emitted, not verified

The dashboard and ingestion job export these when the code path runs. They
need an authenticated session, enrolled repositories or optional features
that the verification deployment did not exercise.

| Area | Spans | Metrics |
|------|-------|---------|
| GitHub and OAuth HTTP clients | `{METHOD} github`, `{METHOD} github-oauth` CLIENT spans with only method, `peer.service`, `server.address`, `server.port`, status and `error.type` | `http.client.request.duration` |
| Failed spans | `exception` event with a bounded `exception.type` and the span's fixed status description | — |
| Query engine | `cao_dashboard.query.execute` with cost and structure attributes (rows, bytes, joins, aggregates, push-down) | — |
| Query cache | `cao_dashboard.query.cache.lookup`, `.store` | `cao_dashboard.query.cache.operations`, `.duration`, `.result.bytes`, `.retired` |
| Authentication | `GET /auth/callback`, `cao_dashboard.auth.revalidate`, `cao_dashboard.auth.mcp`; `cao_dashboard.auth.decision` events | `cao_dashboard.auth.decision.count`, `cao_dashboard.auth.callback.count` |
| MCP endpoint | MCP request and tool-call spans | — |
| Collection | `cao_dashboard.collection.refresh`, `.backfill`, `.webhook.admit` | `cao_dashboard.collection.refresh.{count,duration}`, `cao_dashboard.collection.backfill.{run.count,duration,page.count,run_discovered.count,run_task_queued.count,run_task_deduplicated.count,enumeration_failure.count,enrollment_wait.count}` |
| Admission gate | `cao_dashboard.admission.{identity.verify,policy.evaluate,decision.resolve,replay.check,keys.refresh,run.publish}`, `cao_dashboard.admission.conclusion.{authorize,record,publish}` | — |
| Token broker | `cao_dashboard.token_broker.{identity.verify,policy.evaluate,credential.issue,credential.revoke}` | — |
| GitHub quota | `cao_githubquota.<operation>` | `cao_githubquota.operation.{count,duration}`, `cao_githubquota.bucket.{remaining,reserved,available,parked}` |
| Hosted CLI | `cao_hostedcli.command.execute`, `cao_hostedcli.token.{mint,revoke}` | `cao_hostedcli.command.{count,duration}`, `cao_hostedcli.token.{operation.count,pooled,pending_revocations}`, `cao_hostedcli.lease.held` |
| Audit | — | `cao_audit.event.count`, `cao_audit.append.duration`, `cao_audit.mirror.count` |
| Session archive | `cao_dashboard.session_archive.publish` | — |
| Redis (session lake) | Redis command spans | Redis command duration |
| Webhook gateway (`cao-webhook-gateway`) | `cao_webhookgateway.<stage>`, `cao_webhookgateway.attempt` | `cao_webhookgateway.operation.{count,duration}`, `queue.{age,depth,oldest_age,retained.rows,retained.bytes}`, `retry.count`, `workers.{active,utilization}`, `tenant.utilization`, lease and queue recovery counters |
| Logs | Structured `logger` records | Exported only with `CAO_OTEL_LOGS_ENABLED=true` |

The webhook gateway and collector worker are instrumented and call
`telemetry.Setup`, but the Azure Container Apps base profile does not deploy
them. Their OTLP wiring must be added when those workloads are staged.

Failed application spans set an error status and record an `exception` event
through `telemetry.MarkSpanFailed`, so failures appear in App Insights
`exceptions` as well as failed requests and dependencies. The event carries
only a bounded type and the fixed status description, never the raw error text.
The GitHub client transport does not use `otelhttp` because its spans record
`url.full`, which contains repository paths and OAuth codes.

### Outside the Go server

| Source | Current telemetry | Reaches Azure Monitor |
|--------|-------------------|-----------------------|
| gh-aw workflows (GitHub-hosted runners) | gh-aw OTLP spans when `GH_AW_DEFAULT_OTLP_ENDPOINT` is set; `central-agentic-ops.dispatcher` span from `shared/control.md`; optional Datadog, Grafana and Sentry fan-out | No |
| Browser dashboard | `X-Trace-Id` / `X-Span-Id` response headers for correlation; no client SDK | No |
| `cao-cli-relay` | None by design; host-side `cao_hostedcli.*` spans cover each relay run | Through `cao-dashboard` |
| Azure platform resources | Container Apps console and system logs; Azure platform metrics (always available in Azure Monitor metrics) | Logs and platform metrics only |

## Gap status

Phase 2 (Go) and phase 3 (Azure profile) closed every gap that needs no
product or privacy decision. Items 9 and 10 remain open.

| # | Gap | Status |
|---|-----|--------|
| 1 | No outbound HTTP client spans | Closed. `telemetry.ClientTransport` wraps the GitHub App, GitHub resource, native collection and OAuth clients. |
| 2 | Errors not recorded as exceptions | Closed. `MarkSpanFailed` replaces bare `SetStatus(codes.Error)` and adds a bounded `exception` event. |
| 3 | No `service.instance.id` | Closed. Uses `CONTAINER_APP_REPLICA_NAME`, then `HOSTNAME`. |
| 4 | No sampling in the Azure profile | Closed. `telemetryTraceSamplePercent` sets a parent-based ratio sampler. Sampled counts are not extrapolated, so count-based alert thresholds apply to kept spans. |
| 5 | Cumulative explicit-bucket histograms | Closed. The SDK honors the temporality preference; exponential histograms are opt-in until Azure Monitor workspace support is verified. |
| 6 | `cao-cli-relay` has no telemetry | Not applicable. The relay has no network except its policy-controlled socket, so OTLP export would fail or bypass egress policy. Host-side `cao_hostedcli.*` spans cover relay runs. |
| 7 | OTLP logs off in Azure | Closed. `telemetryLogsEnabled` (default `false`); review log content before enabling. |
| 8 | Webhook gateway and collector worker not wired | Not applicable. The Container Apps profile deploys neither workload; wire OTLP when they are staged. |
| 9 | gh-aw workflow telemetry cannot reach Azure | Open. Needs an authenticated public OTLP ingress decision. |
| 10 | No browser telemetry | Open. Needs a privacy review. |
| 11 | No diagnostic settings for PostgreSQL, Key Vault or ACR | Closed. Diagnostic settings named `cao-telemetry`. |
| 12 | No alerts, workbooks or availability tests | Closed. Log alerts for failed requests, failed dependencies (excluding expected 404/410), ingestion failures and collector export errors; metric alerts for PostgreSQL CPU and storage and collector restarts; a `CAO operations` workbook; an opt-in `/api/health` availability test. Alerts notify `telemetryActionGroupId` when set. |
## Verify

After deployment, allow 3–5 minutes for ingestion and run:

```kusto
// Application Insights (Logs)
requests | summarize count() by cloud_RoleName, name | order by count_ desc
dependencies | summarize count() by cloud_RoleName, type, name
```

```kusto
// Log Analytics workspace
OTelSpans | summarize count() by ServiceName, SpanName
ContainerAppConsoleLogs | where ContainerAppName endswith "-otelcol" | project TimeGenerated, Log
```

For metrics, query the Azure Monitor workspace's Prometheus endpoint or use
**Metrics** on the workspace resource, for example
`http_server_request_duration_seconds_count`.

## Data handling

- Telemetry never carries secrets, tokens, prompts, raw records or payloads.
  New instrumentation must keep attributes low-cardinality and non-sensitive,
  matching the existing `cao_*` conventions.
- Application Insights local authentication is disabled; ingestion is
  Entra-authenticated through the data collection rule.
- Retention follows the Log Analytics workspace and Azure Monitor workspace
  settings.
