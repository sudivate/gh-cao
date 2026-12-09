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
| Platform health (`cao-dashboard`) | — | `cao_dashboard.health.operational.up` and `cao_dashboard.health.data.available` (0/1 gauges), `cao_dashboard.data.age` (seconds since the active publication was evaluated) |
| Ingestion outcome (`cao-ingest`, `cao-dashboard`) | — | `cao_dashboard.ingest.run.count` and `cao_dashboard.ingest.run.duration` by `cao_dashboard.ingest.mode` and `cao_dashboard.ingest.outcome`; unsampled, unlike the `cao_dashboard.ingest.run` span |
| OpenTelemetry Collector | — | Collector self-telemetry (`otelcol_exporter_sent_*`, `otelcol_exporter_send_failed_*`, `otelcol_exporter_queue_size`, `otelcol_exporter_queue_capacity`, `otelcol_receiver_*`, `otelcol_process_*`), routed through the Collector's own metrics pipeline |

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
| 4 | No sampling in the Azure profile | Closed. `telemetryTraceSamplePercent` sets a parent-based ratio sampler. Sampled counts are not extrapolated, so health and SLO alerts use unsampled metrics instead of span counts. |
| 5 | Cumulative explicit-bucket histograms | Closed. The SDK honors the temporality preference; exponential histograms are opt-in until Azure Monitor workspace support is verified. |
| 6 | `cao-cli-relay` has no telemetry | Not applicable. The relay has no network except its policy-controlled socket, so OTLP export would fail or bypass egress policy. Host-side `cao_hostedcli.*` spans cover relay runs. |
| 7 | OTLP logs off in Azure | Closed. `telemetryLogsEnabled` (default `false`); review log content before enabling. |
| 8 | Webhook gateway and collector worker not wired | Not applicable. The Container Apps profile deploys neither workload; wire OTLP when they are staged. |
| 9 | gh-aw workflow telemetry cannot reach Azure | Open. Needs an authenticated public OTLP ingress decision. |
| 10 | No browser telemetry | Open. Needs a privacy review. |
| 11 | No diagnostic settings for PostgreSQL, Key Vault or ACR | Closed. Diagnostic settings named `cao-telemetry`. |
| 12 | No alerts or availability tests | Closed. See [Alerts](#alerts) and the [Runbook](#runbook). No workbook is deployed: campaign and run analytics belong to the CAO dashboard, and Azure Monitor covers platform health. |
| 13 | Readiness and data freshness not observable | Closed. Health gauges and `cao_dashboard.data.age` export on every metric collection. |
| 14 | Collector failures visible only in console logs | Closed. Collector self-telemetry reaches the Azure Monitor workspace; the exporter retries with a bounded queue. |

## Alerts

Platform health and SLO alerts evaluate unsampled metrics in the Azure Monitor
workspace with an Azure Monitor managed Prometheus rule group
(`<prefix>-cao-slo`). Trace sampling does not reduce them. The Collector
converts metrics to delta temporality, so rules aggregate counters and
histograms with `sum_over_time` rather than `rate()` or `increase()`
([PromQL for OpenTelemetry metrics](https://learn.microsoft.com/azure/azure-monitor/metrics/prometheus-opentelemetry-best-practices)).

| Alert | Source | Fires when |
|-------|--------|-----------|
| `cao-operational-store-unavailable` | Prometheus rule | `cao_dashboard.health.operational.up` is 0 for 5 minutes |
| `cao-data-unavailable` | Prometheus rule | No readable canonical publication for 15 minutes |
| `cao-data-stale` | Prometheus rule | `cao_dashboard.data.age` exceeds `maxDataAgeSeconds` (default 26 hours) for 15 minutes |
| `cao-dashboard-telemetry-absent` | Prometheus rule | No dashboard health metrics for 15 minutes |
| `cao-server-errors` | Prometheus rule | More than 5% of requests return 5xx over 5 minutes, sustained 10 minutes |
| `cao-server-latency` | Prometheus rule | Request p95 above 2 seconds over 10 minutes, sustained 15 minutes |
| `cao-ingestion-failed` | Prometheus rule | Any failed ingestion run in the last hour |
| `cao-collector-export-failures` | Prometheus rule | The Collector dropped any spans, metric points or log records in 15 minutes |
| `cao-collector-queue-saturated` | Prometheus rule | The Collector export queue is above 80% for 10 minutes |
| `postgres-cpu`, `postgres-storage` | Platform metric alert | PostgreSQL CPU above 80% or storage above 85% |
| `collector-restarts` | Platform metric alert | The Collector container restarts |
| `failed-dependencies` | Log alert (sampled) | More than 10 sampled failed dependency calls in 15 minutes, excluding expected 404/410 |
| `availability` | Availability test (opt-in) | `/api/health` fails from two or more locations |

Every alert notifies `telemetryActionGroupId` when set and links to its
runbook entry below.

## Runbook

Each section matches an alert name. Run the Kusto queries in the Application
Insights or Log Analytics resource and PromQL in the Azure Monitor workspace
(**Prometheus explorer**). Queries project only names, counts and bounded
attributes.

### cao-operational-store-unavailable

The dashboard cannot ping PostgreSQL or Redis. `/api/health` returns 503.

1. Check the PostgreSQL server state; a stopped flexible server is the common
   cause in test subscriptions (`az postgres flexible-server show --query state`).
2. Inspect failed store calls:
   `dependencies | where success == false | summarize count() by name, resultCode, bin(timestamp, 5m)`.
3. Check `ContainerAppConsoleLogs | where ContainerAppName endswith "-dashboard"`
   for connection or credential errors, and that the runtime password secret
   in Key Vault is current.

### cao-data-unavailable

The operational store is reachable but no canonical publication is active.

1. Confirm the provision job completed, then run the ingest job.
2. Check `cao-ingestion-failed` and
   `sum by ("cao_dashboard.ingest.outcome") (sum_over_time({"cao_dashboard.ingest.run.count"}[1d]))`.

### cao-data-stale

The active publication is older than the freshness threshold.

1. Confirm whether ingestion ran:
   `sum by ("cao_dashboard.ingest.outcome") (sum_over_time({"cao_dashboard.ingest.run.count"}[1d]))`.
2. If no runs appear, the snapshot producer or ingest trigger stopped. If runs
   failed, follow `cao-ingestion-failed`.
3. Raise `maxDataAgeSeconds` only when the reviewed ingestion cadence is slower.

### cao-dashboard-telemetry-absent

No health metrics arrived, so either the dashboard or the telemetry path is
down. Telemetry from both is lost while this fires.

1. Check the dashboard and Collector revisions and replicas
   (`az containerapp revision list`).
2. If the dashboard is healthy, follow `cao-collector-export-failures` and
   check the Collector's role assignment on the data collection rule.

### cao-server-errors

1. Find failing routes:
   `requests | where toint(resultCode) >= 500 | summarize count() by name, resultCode, bin(timestamp, 5m)`.
2. Correlate exceptions:
   `exceptions | summarize count() by type, outerMessage | top 20 by count_`.
3. Check `cao-operational-store-unavailable` and PostgreSQL saturation alerts.
   Request spans are sampled, so counts are lower bounds; the alert uses
   unsampled metrics.

### cao-server-latency

1. Find slow routes:
   `requests | summarize p95 = percentile(duration, 95), count() by name | top 10 by p95`.
2. Find slow queries:
   `dependencies | where name startswith "cao_dashboard" | summarize p95 = percentile(duration, 95) by name | top 10 by p95`.
3. Check `postgres-cpu` and query cache behavior
   (`cao_dashboard.query.cache.operations`).

### cao-ingestion-failed

1. Find the failing stage:
   `ContainerAppConsoleLogs | where ContainerAppName endswith "-ingest" and Log has "snapshot ingestion failed" | project TimeGenerated, Log`.
   The log line records only the stage and error type.
2. Re-run the ingest job after correcting the snapshot or credentials
   (`az containerapp job start`).

### cao-collector-export-failures

The Collector exhausted retries and dropped telemetry.

1. Identify the failing signal by querying each of
   `sum(sum_over_time({"otelcol_exporter_send_failed_spans"}[1h]))`,
   `..._metric_points` and `..._log_records`. Azure Monitor managed Prometheus
   rejects regular-expression metric-name matchers, and a series exists only
   after its first failure.
2. Inspect export errors:
   `ContainerAppConsoleLogs | where ContainerAppName endswith "-otelcol" and Log has_any ("Exporting failed", "Permanent error", "Dropping data") | project TimeGenerated, Log`.
3. HTTP 401 or 403 means the Collector identity lost Monitoring Metrics
   Publisher on the data collection rule; 429 means ingestion throttling.

### cao-collector-queue-saturated

Export is slower than intake; drops follow when the queue fills.

1. Check `cao-collector-export-failures` and Azure Monitor ingestion health.
2. Reduce volume with `telemetryTraceSamplePercent`, or keep
   `telemetryLogsEnabled` off.

### collector-restarts

1. Check `ContainerAppSystemLogs | where ContainerAppName endswith "-otelcol"`
   for OOM kills or probe failures.
2. The `memory_limiter` processor holds the Collector at 80% of its 1 GiB
   limit; sustained pressure needs sampling or more memory.

### postgres-cpu

1. Find expensive queries:
   `dependencies | where name == "cao_dashboard.postgres.query" | summarize count(), p95 = percentile(duration, 95) by tostring(customDimensions["db.operation.name"]) | top 10 by count_`.
2. Check whether ingestion or collection backfill coincides with the spike, or
   scale the server SKU.

### postgres-storage

1. Review retention (`postgresRunRetentionDays`) and table growth in the
   PostgreSQL `allLogs` diagnostics.
2. Increase storage before it reaches 100%; flexible server storage cannot shrink.

### failed-dependencies

1. Group by target:
   `dependencies | where success == false and resultCode !in ("404", "410") | summarize count() by type, target, name, resultCode`.
2. GitHub `403` or `429` indicates quota pressure; check
   `cao_githubquota.bucket.available`.

### availability

1. Confirm from outside Azure: `curl -i https://<dashboard>/api/health`.
2. A 503 follows `cao-operational-store-unavailable`; a 421 indicates the
   trusted proxy CIDRs do not include the Container Apps ingress range.
3. Check ingress and certificate state on the dashboard Container App.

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
