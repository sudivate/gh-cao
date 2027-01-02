# Implementation status

Source SHA: `071b9b99ea68cecade26b74ef207ef7188c7f7c9` (previous slices authored at `7cb5134d…` / `93614994…` / `2fbe39c5…` / `a19872d3…`)
Governing contracts: `specs/control-architecture.md` (working draft v1.0.0) for the policy kernel;
`specs/server-operational-storage.md` (PostgreSQL operational adapter, `AuditLog`) for the storage slice;
`specs/control-architecture.md` §6.3/§5.4/CAO-EXE-001 for the orchestrator record slice (this revision).
`.github/workflows/shared/*`, `server/internal/operational/**` and `server/postgres/operational-grants.sql` are comparison evidence only.

## Implemented and verified (`mvn verify`: 88 tests, 0 failures, 0 skipped; baseline was 73)

| Spec reference | Behavior |
| --- | --- |
| CAO-CFG-002/003/004, T-CFG-001/002 | Strict parse: UTF-8, object root, `version` 1, duplicate keys, unknown properties, expressions rejected; Appendix A.1 accepted |
| T-CFG-004, A.2 | Execution fields (`engine`, `permissions`, `safe-outputs`, ...) rejected |
| CAO-CFG-007, T-CFG-005 | `debug` rejected in defaults, campaign, target and worker `max-mode` |
| §5.3 | Wildcard-free owner/repository scope; bounds 1..1000 / 1..100; slug identifiers; unique workflow per campaign |
| §5.4, T-RES-002/003 | Precedence defaults < campaign < exact target < worker ceiling; dispatch narrowing only; widening throws |
| T-ARC-001, T-ARC-003 | Out-of-scope target rejected; deprecated budget validated and ignored |
| §6.4, T-RES-004/005 | `WorkerRevalidator`: current policy intersected with the parent `DispatchEnvelope`; narrowing/revocation honored, broadening never widens; identity/target mismatch fatal |
| §6.3, T-RES-006/007 (worker only) | `EffectiveRecord`: worker/denial record with status, reason, identity, mode, repo, workflow SHA, policy digest, schema version, time, envelope |
| CAO-EXE-004, §6.3, T-EXE-002..005 (evidence-model level) | `ManualDebugAdmission`: single-run debug worker admitted only for `workflow_dispatch`, human non-bot actor equal to triggering actor, write/maintain/admin permission, matching target/output repos, `debug` event mode, no dispatcher correlation inputs; policy resolution (identity, enablement, scope, limits) still applies; record carries `launch_kind: manual-debug`, `debug_actor`, `safe_outputs_staged: true`, empty correlation fields, no envelope, empty candidate/worker lists. Missing evidence fails closed. Expected denials return a plain denial record |
| §6.3 orchestrator record, CAO-EXE-001 (planning only), T-RES-007 (orchestrator half) | `OrchestratorPlanner` builds the authorized orchestrator effective record from an authorized resolution: inventory version, cell/batch identity and counts, configured (`max_repos`) and effective (`effective_max_repos` = min(policy cap, ceil(rollout% × candidates), ⌊dispatch_max ÷ eligible-workers-per-target⌋)) caps, `repo_source`/`repo_error`, bounded `candidate_repositories` with per-target `safe_output_mode` (request can only lower it), `worker_workflows` with eligibility and the four JS skip reasons, and `policy_source`. Inventory read is bounded by `control-plane.inventory.max-scan-repositories`; every returned repository must be inside owner/repository scope; read/catalog failure, oversized result, out-of-range batch, bad SHA, empty worker list, bad `dispatch_max`, foreign owner or non-central review destination all throw and yield no record |
| §6.3 inventory version, `control-plane.inventory` | `InventoryPartition` reproduces JS `inventoryDigest`/`createInventory`: unique-by-id, id-sorted, `JSON.stringify` bytes (including lone surrogates and control escapes), `sha256:` version, `id % cell-count` cell, batch slice, `batch_id`. A fixture produced by running the JS function at the source SHA is asserted hash-equal. `PolicyParser` now parses `control-plane.inventory` (defaults 1000/1/0/100000/0; cell-index < cell-count) instead of rejecting it |
| §7, Appendix B | `campaign-undeclared`, `campaign-disabled`, `worker-disabled` denials; unknown worker fatal; policy SHA-256 digest recorded |
| `server/spec/generated/openapi.json` `/api/health`, `/api/readiness` | JDK `HttpServer` on numeric loopback (non-loopback needs `CAO_ALLOW_NON_LOOPBACK=true`); HealthResponse/ReadinessResponse/OperationalState/DataState shapes; 503 when operational store or canonical data is missing (always today: `ServiceState.unconfigured()`); all capabilities `unsupported`; 404/405 otherwise; `Cache-Control: no-store`; 503 once shutdown begins; env config validation |
| `specs/server-operational-storage.md` — PostgreSQL operational adapter, `AuditLog` | `PostgresOperationalStore` implements the audit service over real PostgreSQL (tested against a disposable loopback PostgreSQL 18 started by the tests, never skipped): append serializes on the locked `cao_operational_namespaces` row, gap-free per-namespace sequence, database `clock_timestamp()` truncated to ms, `hash = SHA-256(prev_hash ‖ record)` over the stored canonical record; `list` (filter by event/actor/after-sequence, limit ≤ 1000); `verify` (repeatable-read read-only) detects edits, gaps, broken chain, indexed-column divergence, anchor mismatch and head truncation; anchors before the retained window count as expired |
| Same — canonical record compatibility | `CanonicalAudit` reproduces Go `encoding/json` bytes (HTML-safe escapes, U+2028/2029, UTF-8 key order, shortest RFC 3339 fraction, `omitempty`); a TSV of rows generated by the real `audit.go` at the source SHA is asserted byte- and hash-equal, and rows with those exact bytes inserted into PostgreSQL verify in Java and can be extended by Java |
| Same — input bounds | event name/actor ≤ 1024 bytes, no NUL, outcome ∈ success/denied/failure, ≤ 64 attributes, values ≤ 4096 bytes, record ≤ 64 KiB; lone surrogates rejected |
| Same — runtime/owner separation | `open` runs no DDL and fails closed when the namespace is unprovisioned, at another schema version, or its stored capacity config differs; `OperationalBootstrap` (owner only, `BootstrapMain`) creates the audit subset of the Go schema (append-only trigger, owner-only namespace delete guard, `cao_operational_retain_audit` SECURITY DEFINER with pinned search path, PUBLIC revoked). Tests prove a SELECT/INSERT-only runtime role cannot run DDL, UPDATE/DELETE audit rows, delete namespaces or call retention; retention deletes a contiguous oldest prefix (≤ 512, ≥ 400 days kept, newest row always kept) |
| Same — transport | `PostgresEndpoint`: `postgres://` only, one TCP host, non-loopback requires `sslmode=verify-full` (`require`/`verify-ca`/`prefer` rejected), unknown URL parameters and Unix sockets rejected, password absent from `toString()` and errors |
| `/api/health`, `/api/readiness` with the real store | `PostgresServiceState` probes the store on each request: connected when the namespace is provisioned and reachable; stopping the database flips `operational.connected`/`recoveryReady` to false. Data stays unavailable (503) because canonical storage is not implemented. `Main` opens `CAO_POSTGRES_URL` (namespace `CAO_OPERATIONAL_NAMESPACE`, else `CAO_DATABASE_NAMESPACE`, else `hosted-dashboard`) and exits non-zero for an insecure, invalid or unprovisioned store |
| Packaging (`Dockerfile`) | Non-root uid 10001, env-configured port, shutdown hook. Image NOT built (no Docker); not deployed |

## Partial

- Orchestrator record: `InventorySource` and `WorkflowCatalog` are domain contracts with **no GitHub-backed adapter**; tests use in-memory fakes, so nothing proves live inventory/workflow-listing behavior, API-capacity handling, archived/disabled handling beyond passing metadata through, or credential reach (§6.2 step 6). Review destinations other than the control repository (private-repository verification) and live-mode target-bound destinations per candidate are not implemented (only the control repository is accepted for review). The `orchestrator_credits`/`monthly_*` deprecated JS fields and `activation_ready`/incomplete-record path are omitted. The record is built in memory; nothing writes `/tmp/gh-aw/agent/control-precompute.json` or emits `noop`. Worker ids for `configured_workflows` are caller-supplied; the Java code does not parse the compiled workflow frontmatter.
- Contradiction noted, not resolved: CAO-RES-001 requires the resolver to be dependency-free Node.js, so this Java resolver is experimental evidence only and cannot be a conforming control component under that clause.

- Operational adapter covers only the `AuditLog` service and its tables. Capabilities in health/readiness remain `unsupported` because no other operational service (cache, limiter, sessions, revocations, leases, queue, quota, CLI commands) exists; the Go `Audit` capability has no field in the OpenAPI `OperationalCapabilities`.
- Audit: no `admin.rebuild.*` lifecycle callers, no atomic audited operations, no evidence-reader/retention role provisioning (`operational-grants.sql` is only mirrored for the audit grants in tests), no `RetainAudit` Java wrapper (retention SQL is exercised directly), no connection pool (bounded per-call connections, max 4), no cancellation propagation beyond JDBC query timeouts, and the fixed default capacity config is the only accepted one.
- Schema owner DDL is an audit-only subset of `server/internal/operational/postgres/schema.sql`; the Go store's full contract (records, cache, queues, webhook tables) is not reproduced, so a database provisioned by Go and one by Java are not interchangeable beyond the audit tables.
- Real TLS to a remote PostgreSQL was not exercised (only URL validation); the packaged-jar smoke (BootstrapMain → Main → Java HTTP client on 127.0.0.1) used trust auth on numeric loopback and observed 503 with `operational.connected=true`; an unprovisioned namespace exited 1. A curl smoke was denied by the sandbox, so a Java client was used.

- Health/readiness: no per-client rate limiting (429), no authorized `revision`/`counts` details. curl smoke of the packaged jar was denied by the sandbox; only startup (`listening on 127.0.0.1:18080`) was observed. HTTP behavior is verified by in-process tests over real loopback sockets.

- Debug mode: admission logic takes caller-supplied `ManualDebugEvidence`; nothing yet reads the authoritative GitHub event or checks permission live (T-RES-008 recheck at precompute is the caller's duty), and gh-aw staging (T-GHA-004) is out of scope. Ordinary `PolicyResolver` still rejects `debug`; persistent debug policy stays invalid.
- Policy schema: only `scope`, `defaults`, `campaigns` (mode, caps, targets, workers). Not a full JSON Schema validation.

## Not implemented

Standalone effective records, standalone workflows and operations, GitHub-backed inventory/workflow adapters,
`inventory`, `web.host`, host extensions, `target-authority`, authority envelopes,
exact-SHA policy fetch, canonical ingestion/storage (PostgreSQL), Dashboard Language
execution, all other HTTP routes, authentication, operational state beyond `AuditLog` (sessions, revocations, leases, queues, quota, rate limiting, CLI commands), canonical PostgreSQL adapter, container image build verification.

## Blocked

None. Environment note: the sandbox JDK truststore was empty and `~/.m2` unwritable, so Maven ran with a truststore built from the system CA bundle (`MAVEN_OPTS=-Djavax.net.ssl.trustStore=…`) and `-Dmaven.repo.local` under /tmp (local only). PostgreSQL server binaries (`/usr/lib/postgresql/<n>/bin` or `CAO_TEST_POSTGRES_BIN`) are required for `verify`; their absence fails the build rather than skipping.

## Next bounded slice

Either a GitHub-read `InventorySource`/`WorkflowCatalog` adapter against a local HTTP simulator (no live GitHub), plus
private-repository review-destination verification; or the canonical PostgreSQL storage slice below.

Canonical PostgreSQL storage (deferred again): read `server/spec/storage.tsp` and `specs/dashboard-data.md` §§ on ingestion,
bring up a separate canonical namespace/adapter, ingest a synthetic canonical JSONL fixture through a Java ingestion
contract, and drive `data.available`/`evaluatedAt` from the published revision. Alternatively, orchestrator/standalone
effective records (control-architecture §6.3).
