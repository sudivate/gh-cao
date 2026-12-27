package org.cao.backend.policy;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.List;
import org.junit.jupiter.api.Test;

/** Orchestrator precompute: specs/control-architecture.md §4.4, §5.3 (inventory), §6.2, §6.3, §7, T-RES-007. */
class OrchestratorPlannerTest {
    private static final String CONTROL = "acme/control";
    private static final String SHA = "0123456789abcdef0123456789abcdef01234567";
    private static final Clock CLOCK = Clock.fixed(Instant.parse("2026-01-02T03:04:05Z"), ZoneOffset.UTC);

    private static ControlPolicy policy(String inventory, String scope, String campaign) {
        String json = "{\"version\":1,\"control-plane\":{" + inventory + scope
                + "\"campaigns\":{\"dep\":" + campaign + "}}}";
        return PolicyParser.parse(json.getBytes(StandardCharsets.UTF_8));
    }

    private static final String WORKERS = "\"workers\":{\"planner\":{\"workflow\":\"dep-planner\"},"
            + "\"off\":{\"workflow\":\"dep-off\",\"enabled\":false}}";

    private static RepositoryInfo repo(long id, String name) {
        return new RepositoryInfo(id, name, false, false, true, "2026-01-02T03:04:05Z", "main");
    }

    private static OrchestratorEvidence evidence(List<RepositoryInfo> repositories) {
        return new OrchestratorEvidence(InventorySnapshot.complete("organization", repositories),
                List.of("dep-planner", "dep-off", "dep-ghost"),
                List.of(new WorkflowInfo(1, "Planner", ".github/workflows/dep-planner.lock.yml", "active"),
                        new WorkflowInfo(2, "Off", ".github/workflows/dep-off.lock.yml", "active")),
                4, CONTROL, null);
    }

    private static ResolutionRequest request(String mode, Integer max, Integer rollout) {
        return new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dep", null, null, mode, max, rollout);
    }

    private static List<RepositoryInfo> ten() {
        return List.of(repo(10, "acme/a"), repo(3, "acme/b"), repo(4, "acme/c"), repo(5, "acme/d"),
                repo(6, "acme/e"), repo(7, "acme/f"), repo(8, "acme/g"), repo(9, "acme/h"),
                repo(1, "acme/i"), repo(2, "acme/j"));
    }

    @Test
    void authorizedRecordCarriesRoleSpecificFields() {
        ControlPolicy p = policy("", "", "{\"max-repositories\":8," + WORKERS + "}");
        JsonNode r = OrchestratorPlanner.plan(p, request(null, null, null), evidence(ten()), SHA, CLOCK);
        assertTrue(r.get("authorized").asBoolean());
        assertEquals("orchestrator", r.get("control_role").asText());
        assertEquals("review", r.get("safe_output_mode").asText());
        assertEquals(SHA, r.get("policy_source").get("sha").asText());
        assertEquals(p.digest(), r.get("policy_sha256").asText());
        assertEquals("organization", r.get("repo_source").asText());
        assertEquals(10, r.get("candidate_repositories").size());
        assertEquals(1, r.get("candidate_repositories").get(0).get("id").asInt());
        assertEquals("review", r.get("candidate_repositories").get(0).get("safe_output_mode").asText());
        assertEquals(3, r.get("worker_workflows").size());
        // One eligible worker, dispatch_max 4: cap = min(8, ceil(10*100/100), 4/1)
        assertEquals(4, r.get("effective_max_repos").asInt());
        assertFalse(r.has("dispatch_envelope"));
    }

    @Test
    void workerSkipReasonsFollowReferenceVocabulary() {
        ControlPolicy p = policy("", "", "{" + WORKERS + "}");
        JsonNode workers = OrchestratorPlanner.plan(p, request(null, null, null), evidence(ten()), SHA, CLOCK)
                .get("worker_workflows");
        assertTrue(workers.get(0).get("eligible").asBoolean());
        assertEquals("worker disabled by control-plane policy", workers.get(1).get("skip_reason").asText());
        assertEquals("worker is not part of installed campaign", workers.get(2).get("skip_reason").asText());
        assertFalse(workers.get(2).get("eligible").asBoolean());
    }

    @Test
    void disabledWorkflowAndMissingWorkflowAreNotEligible() {
        ControlPolicy p = policy("", "", "{\"workers\":{\"planner\":{\"workflow\":\"dep-planner\"},"
                + "\"gone\":{\"workflow\":\"dep-gone\"}}}");
        OrchestratorEvidence e = new OrchestratorEvidence(
                InventorySnapshot.complete("organization", ten()), List.of("dep-planner", "dep-gone"),
                List.of(new WorkflowInfo(1, "Planner", ".github/workflows/dep-planner.lock.yml", "disabled_manually")),
                2, CONTROL, null);
        JsonNode r = OrchestratorPlanner.plan(p, request(null, null, null), e, SHA, CLOCK);
        assertEquals("worker workflow disabled", r.get("worker_workflows").get(0).get("skip_reason").asText());
        assertEquals("worker workflow unavailable", r.get("worker_workflows").get(1).get("skip_reason").asText());
        assertEquals(0, r.get("effective_max_repos").asInt());
    }

    // §5.3: deterministic partitioning, id % cell-count == cell-index, then one batch.
    @Test
    void cellAndBatchPartitionIsDeterministicAndOrderIndependent() {
        ControlPolicy p = policy("\"inventory\":{\"cell-count\":2,\"cell-index\":0,\"batch-size\":2,\"batch-index\":1},",
                "", "{" + WORKERS + "}");
        List<RepositoryInfo> reversed = ten().reversed();
        JsonNode first = OrchestratorPlanner.plan(p, request(null, null, null), evidence(ten()), SHA, CLOCK);
        JsonNode second = OrchestratorPlanner.plan(p, request(null, null, null), evidence(reversed), SHA, CLOCK);
        assertEquals(first, second);
        // even ids: 2,4,6,8,10 -> batches [2,4],[6,8],[10]; batch-index 1 = [6,8]
        assertEquals(5, first.get("cell_repository_count").asInt());
        assertEquals(3, first.get("batch_count").asInt());
        assertEquals(6, first.get("candidate_repositories").get(0).get("id").asInt());
        assertEquals(8, first.get("candidate_repositories").get(1).get("id").asInt());
        assertEquals(2, first.get("candidate_repositories").size());
        assertTrue(first.get("batch_id").asText().endsWith(":cell-0-of-2:batch-1-of-3"));
    }

    @Test
    void duplicateIdsCollapseAndOutOfRangeBatchIsFatal() {
        ControlPolicy p = policy("\"inventory\":{\"batch-size\":5,\"batch-index\":2},", "", "{" + WORKERS + "}");
        assertThrows(PolicyException.class,
                () -> OrchestratorPlanner.plan(p, request(null, null, null), evidence(ten()), SHA, CLOCK));
        ControlPolicy q = policy("", "", "{" + WORKERS + "}");
        List<RepositoryInfo> dup = List.of(repo(1, "acme/a"), repo(1, "acme/a"));
        assertEquals(1, OrchestratorPlanner.plan(q, request(null, null, null), evidence(dup), SHA, CLOCK)
                .get("inventory_repository_count").asInt());
    }

    // Digest input mirrors JSON.stringify per repository (vector computed by the Node reference algorithm).
    @Test
    void inventoryVersionMatchesReferenceAlgorithmVector() {
        List<RepositoryInfo> repositories = List.of(
                new RepositoryInfo(30, "acme/zeta", false, false, true, "2026-01-02T03:04:05Z", "main"),
                new RepositoryInfo(7, "acme/web", false, false, false, null, "ma\"in\\é\u2028\u0001"),
                new RepositoryInfo(12, "acme/old", true, false, true, "2025-12-31T23:59:59Z", "trunk"));
        InventoryPartition partition = InventoryPartition.of(repositories, ControlPolicy.Inventory.DEFAULTS);
        assertEquals("sha256:8cf92b582051284abc25b4e6d313ce52b7d0513cf0c55528833487a65a47ac05",
                partition.version());
        assertEquals(7, partition.candidates().get(0).id());
    }

    @Test
    void rolloutAndMaxRepositoriesNarrowTheCap() {
        ControlPolicy p = policy("", "", "{\"max-repositories\":9,\"rollout-percent\":30," + WORKERS + "}");
        JsonNode r = OrchestratorPlanner.plan(p, request(null, null, null), evidence(ten()), SHA, CLOCK);
        assertEquals(3, r.get("effective_max_repos").asInt()); // ceil(10 * 30 / 100)
        JsonNode narrowed = OrchestratorPlanner.plan(p, request(null, 2, 10), evidence(ten()), SHA, CLOCK);
        assertEquals(1, narrowed.get("effective_max_repos").asInt());
        assertThrows(PolicyException.class,
                () -> OrchestratorPlanner.plan(p, request(null, 10, null), evidence(ten()), SHA, CLOCK));
        assertThrows(PolicyException.class,
                () -> OrchestratorPlanner.plan(p, request("live", null, null), evidence(ten()), SHA, CLOCK));
    }

    // T-ARC-001: credentials reach more than policy admits; out-of-scope repositories are never candidates.
    @Test
    void outOfScopeRepositoriesAreNeverAdmitted() {
        ControlPolicy p = policy("", "\"scope\":{\"allowed-repositories\":[\"acme/a\",\"acme/b\"]},",
                "{" + WORKERS + "}");
        List<RepositoryInfo> mixed = List.of(repo(1, "acme/a"), repo(2, "acme/b"), repo(3, "acme/secret"),
                repo(4, "evil/a"));
        JsonNode r = OrchestratorPlanner.plan(p, request(null, null, null), evidence(mixed), SHA, CLOCK);
        assertEquals(2, r.get("candidate_repositories").size());
        assertEquals(2, r.get("inventory_repository_count").asInt());
        ControlPolicy owners = policy("", "\"scope\":{\"allowed-owners\":[\"acme\"]},", "{" + WORKERS + "}");
        assertEquals(3, OrchestratorPlanner.plan(owners, request(null, null, null), evidence(mixed), SHA, CLOCK)
                .get("candidate_repositories").size());
    }

    @Test
    void perTargetModeNarrowsAndLiveRequestsCannotWiden() {
        ControlPolicy p = policy("", "", "{\"mode\":\"live\",\"targets\":{\"acme/a\":{\"mode\":\"review\"}},"
                + WORKERS + "}");
        OrchestratorEvidence e = evidence(List.of(repo(1, "acme/a"), repo(2, "acme/b")));
        JsonNode live = OrchestratorPlanner.plan(p, request(null, null, null), e, SHA, CLOCK);
        assertEquals("live", live.get("safe_output_mode").asText());
        assertEquals("review", live.get("candidate_repositories").get(0).get("safe_output_mode").asText());
        assertEquals("live", live.get("candidate_repositories").get(1).get("safe_output_mode").asText());
        JsonNode lowered = OrchestratorPlanner.plan(p, request("review", null, null), e, SHA, CLOCK);
        assertEquals("review", lowered.get("candidate_repositories").get(1).get("safe_output_mode").asText());
    }

    @Test
    void unavailableOrMissingEvidenceFailsClosed() {
        ControlPolicy p = policy("", "", "{" + WORKERS + "}");
        ResolutionRequest r = request(null, null, null);
        OrchestratorEvidence good = evidence(ten());
        assertThrows(PolicyException.class, () -> OrchestratorPlanner.plan(p, r, null, SHA, CLOCK));
        assertThrows(PolicyException.class, () -> OrchestratorPlanner.plan(p, r, new OrchestratorEvidence(
                InventorySnapshot.unavailable("organization", "rate limited"), good.configuredWorkers(),
                good.workflows(), 4, CONTROL, null), SHA, CLOCK));
        assertThrows(PolicyException.class, () -> OrchestratorPlanner.plan(p, r, new OrchestratorEvidence(
                good.inventory(), good.configuredWorkers(), null, 4, CONTROL, null), SHA, CLOCK));
        assertThrows(PolicyException.class, () -> OrchestratorPlanner.plan(p, r, new OrchestratorEvidence(
                good.inventory(), List.of(), good.workflows(), 4, CONTROL, null), SHA, CLOCK));
        assertThrows(PolicyException.class, () -> OrchestratorPlanner.plan(p, r, new OrchestratorEvidence(
                good.inventory(), good.configuredWorkers(), good.workflows(), 0, CONTROL, null), SHA, CLOCK));
        assertThrows(PolicyException.class, () -> OrchestratorPlanner.plan(p, r, new OrchestratorEvidence(
                new InventorySnapshot("cache", ten(), ""), good.configuredWorkers(), good.workflows(), 4, CONTROL,
                null), SHA, CLOCK));
        assertThrows(PolicyException.class, () -> OrchestratorPlanner.plan(p, r, good, "abc", CLOCK));
    }

    @Test
    void scanCeilingTruncatesOrganizationButRejectsEnrolledOverflow() {
        ControlPolicy p = policy("\"inventory\":{\"max-scan-repositories\":3},", "", "{" + WORKERS + "}");
        OrchestratorEvidence org = evidence(ten());
        JsonNode r = OrchestratorPlanner.plan(p, request(null, null, null), org, SHA, CLOCK);
        assertEquals(3, r.get("inventory_repository_count").asInt());
        assertTrue(r.get("inventory_truncated").asBoolean());
        OrchestratorEvidence enrolled = new OrchestratorEvidence(InventorySnapshot.complete("allowed_repos", ten()),
                org.configuredWorkers(), org.workflows(), 4, CONTROL, null);
        assertThrows(PolicyException.class,
                () -> OrchestratorPlanner.plan(p, request(null, null, null), enrolled, SHA, CLOCK));
    }

    // CAO-EXE-001 / validateOutputDestination: review destinations must be central or verifiably private.
    @Test
    void reviewDestinationMustBeCentralOrVerifiedPrivateWithinScope() {
        ControlPolicy p = policy("", "", "{" + WORKERS + "}");
        ResolutionRequest r = request(null, null, null);
        OrchestratorEvidence base = evidence(ten());
        assertThrows(PolicyException.class, () -> OrchestratorPlanner.plan(p, r, withDestination(base, "acme/review",
                null), SHA, CLOCK));
        assertThrows(PolicyException.class, () -> OrchestratorPlanner.plan(p, r, withDestination(base, "acme/review",
                false), SHA, CLOCK));
        assertThrows(PolicyException.class, () -> OrchestratorPlanner.plan(p, r, withDestination(base, "other/review",
                true), SHA, CLOCK));
        assertThrows(PolicyException.class, () -> OrchestratorPlanner.plan(p, r, withDestination(base, "bad", true),
                SHA, CLOCK));
        assertEquals("acme/review", OrchestratorPlanner.plan(p, r, withDestination(base, "acme/review", true),
                SHA, CLOCK).get("safe_output_repo").asText());
    }

    @Test
    void deniedOrchestratorProducesRecordWithoutCandidatesOrEvidenceUse() {
        ControlPolicy p = policy("", "", "{\"enabled\":false}");
        JsonNode r = OrchestratorPlanner.plan(p, request(null, null, null), null, SHA, CLOCK);
        assertFalse(r.get("authorized").asBoolean());
        assertEquals("campaign-disabled", r.get("reason").asText());
        assertEquals(0, r.get("candidate_repositories").size());
        assertEquals(0, r.get("worker_workflows").size());
        assertEquals(0, r.get("effective_max_repos").asInt());
        ResolutionRequest unknown = new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "nope", null, null, null, null,
                null);
        assertEquals("campaign-undeclared",
                OrchestratorPlanner.plan(p, unknown, null, SHA, CLOCK).get("reason").asText());
    }

    @Test
    void workerRequestsAndAuthorizedOrchestratorViaEffectiveRecordAreRejected() {
        ControlPolicy p = policy("", "", "{" + WORKERS + "}");
        ResolutionRequest worker = new ResolutionRequest(Role.WORKER, CONTROL, "dep", "planner", "acme/a", null, null,
                null);
        assertThrows(PolicyException.class,
                () -> OrchestratorPlanner.plan(p, worker, evidence(ten()), SHA, CLOCK));
        Resolution authorized = PolicyResolver.resolve(p, request(null, null, null));
        assertThrows(PolicyException.class, () -> EffectiveRecord.build(p, authorized, null, SHA, CLOCK));
    }

    private static OrchestratorEvidence withDestination(OrchestratorEvidence e, String destination, Boolean isPrivate) {
        return new OrchestratorEvidence(e.inventory(), e.configuredWorkers(), e.workflows(), e.dispatchMaximum(),
                destination, isPrivate);
    }
}
