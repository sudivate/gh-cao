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
  (`ContainerAppConsoleLogs_CL`, `ContainerAppSystemLogs_CL`). They are not
  OpenTelemetry signals.

## Configuration surface

| Setting | Effect | Azure profile value |
|---------|--------|---------------------|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Shared OTLP/HTTP endpoint for all signals | Internal collector URL |
| `OTEL_EXPORTER_OTLP_{TRACES,METRICS,LOGS}_ENDPOINT` | Per-signal override | Not set |
| `OTEL_SERVICE_NAME` | `service.name` / App Insights `cloud_RoleName` | `cao-dashboard`, `cao-ingest` |
| `OTEL_RESOURCE_ATTRIBUTES` | Extra resource attributes | Not set |
| `OTEL_TRACES_SAMPLER` | SDK sampler | Not set (parent-based always-on) |
| `CAO_OTEL_LOGS_ENABLED` | Enables OTLP log export | Not set (logs off) |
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
| Both | Resource | `service.name`, `service.version`, SDK attributes | `OTelResources`, `cloud_RoleName` |
| Both | Metrics | `http.server.request.duration`, `http.server.request.body.size`, `http.server.response.body.size` | Azure Monitor workspace |
| Both | Metrics | `db.client.operation.duration`, `cao_dashboard.postgres.query.count`, `cao_dashboard.postgres.query.duration` | Azure Monitor workspace |
| Both | Metrics | Go runtime (`go.memory.*`, `go.goroutine.count`, `go.processor.limit`, GC) | Azure Monitor workspace |

### Emitted, not verified

The dashboard and ingestion job export these when the code path runs. They
need an authenticated session, enrolled repositories or optional features
that the verification deployment did not exercise.

| Area | Spans | Metrics |
|------|-------|---------|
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

Application spans set an error status on failure (`SetStatus(codes.Error, …)`),
so failed operations appear as failed requests and dependencies.

### Outside the Go server

| Source | Current telemetry | Reaches Azure Monitor |
|--------|-------------------|-----------------------|
| gh-aw workflows (GitHub-hosted runners) | gh-aw OTLP spans when `GH_AW_DEFAULT_OTLP_ENDPOINT` is set; `central-agentic-ops.dispatcher` span from `shared/control.md`; optional Datadog, Grafana and Sentry fan-out | No |
| Browser dashboard | `X-Trace-Id` / `X-Span-Id` response headers for correlation; no client SDK | No |
| `cao-cli-relay` | None | No |
| Azure platform resources | Container Apps console and system logs; Azure platform metrics (always available in Azure Monitor metrics) | Logs and platform metrics only |

## Needs to be captured

Gaps are ordered by operational value. Items 1–6 are application changes in
the Go server (planned as a follow-up); 7–12 are deployment or product
decisions.

| # | Gap | Impact | Proposed change |
|---|-----|--------|-----------------|
| 1 | No outbound HTTP client spans. GitHub REST/GraphQL, OAuth token exchange and GitHub App calls create no `dependencies`. | Cannot see GitHub latency, failures or rate limiting in the application map. | Wrap outbound `http.Client` transports with `otelhttp.NewTransport`; keep URLs low-cardinality and never record tokens or query strings. |
| 2 | Errors are not recorded as exceptions (`span.RecordError` is unused). | App Insights `exceptions` is empty; failures show only as status codes. | Call `RecordError` with sanitized, non-sensitive error types where `SetStatus(codes.Error)` is set today. |
| 3 | No `service.instance.id`. | Replicas are indistinguishable (`cloud_RoleInstance`). | Set it from the Container Apps replica name (`CONTAINER_APP_REPLICA_NAME`) or `HOSTNAME`. |
| 4 | No sampling configured in the Azure profile. | Every trace is exported; ingestion cost scales with traffic. | Set `OTEL_TRACES_SAMPLER=parentbased_traceidratio` with a reviewed `OTEL_TRACES_SAMPLER_ARG` per deployment. |
| 5 | Explicit-bucket cumulative histograms, converted in the collector. | Works, but adds collector state and coarse percentiles. | Optionally select delta temporality and exponential histograms in the SDK. |
| 6 | `cao-cli-relay` has no telemetry. | Relay failures are only visible in container logs. | Call `telemetry.Setup` and add relay request spans. |
| 7 | OTLP logs are off in Azure. | App Insights `traces` is empty; logs exist only as container console text. | Decide per deployment whether to set `CAO_OTEL_LOGS_ENABLED=true`; review log content for sensitive data first. |
| 8 | Webhook gateway and collector worker are not wired into the Azure profile. | Their existing instrumentation never reaches Azure. | Pass the collector endpoint and service names when those modules are staged. |
| 9 | gh-aw workflow telemetry cannot reach Azure. The collector is internal-only. | No end-to-end view from dispatch to dashboard ingestion. | Add an authenticated, internet-reachable OTLP ingress (for example a separate collector using GitHub OIDC federation to Entra) or forward from an existing vendor; never expose an unauthenticated endpoint. |
| 10 | No browser telemetry. | No page views, client timings or front-end errors. | Evaluate an OpenTelemetry Web or Application Insights JavaScript SDK behind the same origin; requires a privacy review and must not send tokens, prompts or record data. |
| 11 | No diagnostic settings for PostgreSQL, Key Vault or Container Registry. | Slow queries, secret-access audit and image pulls are not in Log Analytics. | Add diagnostic settings to the workspace for those resources. |
| 12 | No alerts, workbooks or availability tests. | Data is collected but nothing notifies operators. | Add alert rules (failed requests, ingestion failures, collector export errors, PostgreSQL saturation), an App Insights workbook and a standard availability test for `/api/health`. |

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
ContainerAppConsoleLogs_CL | where ContainerAppName_s endswith "-otelcol" | project TimeGenerated, Log_s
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
