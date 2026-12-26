package org.cao.backend.policy;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.node.ObjectNode;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.List;
import java.util.Set;
import org.junit.jupiter.api.Test;

class OrchestratorPrecomputeTest {
    private static final String CONTROL = "acme/control";
    private static final String SHA = "0123456789abcdef0123456789abcdef01234567";
    private static final Clock CLOCK = Clock.fixed(Instant.parse("2026-01-02T03:04:05Z"), ZoneOffset.UTC);

    private static final ControlPolicy POLICY = PolicyParser.parse("""
            {"version":1,"control-plane":{
              "scope":{"allowed-owners":["acme"]},
              "inventory":{"cell-count":1,"batch-size":10},
              "defaults":{"max-repositories":10,"rollout-percent":50},
              "campaigns":{
                "dep":{"mode":"live","targets":{"acme/web":{"mode":"review"}},
                  "workers":{"planner":{"workflow":"dep-planner","max-mode":"review"},
                             "fixer":{"workflow":"dep-fixer"},
                             "off":{"workflow":"dep-off","enabled":false}}},
                "paused":{"enabled":false}}}}
            """.getBytes(StandardCharsets.UTF_8));

    private static final List<RepositoryRecord> INVENTORY = List.of(
            repo(1, "acme/web"), repo(2, "acme/api"), repo(3, "acme/docs"), repo(4, "acme/cli"));

    private static RepositoryRecord repo(long id, String name) {
        return new RepositoryRecord(id, name, false, false, true, null, "main");
    }

    private static List<OrchestratorEvidence.WorkflowState> workflows(String fixerState) {
        return List.of(
                new OrchestratorEvidence.WorkflowState(11, "Planner", ".github/workflows/dep-planner.lock.yml", "active"),
                new OrchestratorEvidence.WorkflowState(12, "Fixer", ".github/workflows/dep-fixer.lock.yml", fixerState));
    }

    private static OrchestratorEvidence evidence(List<RepositoryRecord> inventory, int dispatchMax) {
        return new OrchestratorEvidence(inventory, "", List.of("dep-planner", "dep-fixer", "dep-off", "dep-gone"),
                workflows("active"), dispatchMax, CONTROL, Set.of());
    }

    private static ResolutionRequest request(String campaign, String mode, Integer max, Integer rollout) {
        return new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, campaign, null, null, mode, max, rollout);
    }

    private static ObjectNode build(ResolutionRequest request, OrchestratorEvidence evidence) {
        return OrchestratorPrecompute.build(POLICY, request, evidence, SHA, CLOCK);
    }

    @Test
    void authorizedRecordCarriesRoleSpecificProvenance() {
        ObjectNode record = build(request("dep", null, null, null), evidence(INVENTORY, 4));
        assertTrue(record.get("authorized").asBoolean());
        assertEquals("authorized", record.get("reason").asText());
        assertEquals("orchestrator", record.get("control_role").asText());
        assertEquals("live", record.get("safe_output_mode").asText());
        assertEquals(CONTROL, record.get("safe_output_repo").asText());
        assertEquals(SHA, record.get("workflow_sha").asText());
        assertEquals(POLICY.digest(), record.get("policy_sha256").asText());
        assertEquals("2026-01-02T03:04:05Z", record.get("resolved_at").asText());
        assertTrue(record.get("inventory_version").asText().startsWith("sha256:"));
        assertEquals(4, record.get("inventory_repository_count").asInt());
        assertEquals(10, record.get("max_repos").asInt());
        assertEquals(50, record.get("rollout_percent").asInt());
        assertEquals(4, record.get("candidate_repositories").size());
        assertTrue(record.get("batch_id").asText().endsWith(":cell-0-of-1:batch-0-of-1"));
        assertEquals("complete", record.get("inventory_status").asText());
        assertTrue(record.get("activation_ready").asBoolean());
        assertEquals("", record.get("worker").asText());
    }

    @Test
    void capsAreMinimumOfPolicyRolloutAndDispatchShare() {
        // 4 candidates at 50% -> 2; 2 eligible workers, dispatch 4 -> 2 targets; policy cap 10.
        assertEquals(2, build(request("dep", null, null, null), evidence(INVENTORY, 4)).get("effective_max_repos").asInt());
        // dispatch 2 over 2 workers per target -> 1 target.
        assertEquals(1, build(request("dep", null, null, null), evidence(INVENTORY, 2)).get("effective_max_repos").asInt());
        // narrowing request lowers the policy cap and rollout.
        ObjectNode narrowed = build(request("dep", null, 1, 25), evidence(INVENTORY, 10));
        assertEquals(1, narrowed.get("effective_max_repos").asInt());
        assertEquals(25, narrowed.get("rollout_percent").asInt());
    }

    @Test
    void workersReportEligibilityAndSkipReasons() {
        ObjectNode record = build(request("dep", null, null, null), evidence(INVENTORY, 4));
        var workers = record.get("worker_workflows");
        assertEquals(4, workers.size());
        assertTrue(workers.get(0).get("eligible").asBoolean());
        assertEquals("review", workers.get(0).get("max_mode").asText());
        assertEquals("planner", workers.get(0).get("worker").asText());
        assertTrue(workers.get(1).get("eligible").asBoolean());
        assertTrue(workers.get(1).get("max_mode").isNull());
        assertEquals("worker disabled by control-plane policy", workers.get(2).get("skip_reason").asText());
        assertFalse(workers.get(2).get("eligible").asBoolean());
        assertEquals("worker is not part of installed campaign", workers.get(3).get("skip_reason").asText());
    }

    @Test
    void disabledOrUnavailableWorkflowIsNotEligible() {
        OrchestratorEvidence stale = new OrchestratorEvidence(INVENTORY, "", List.of("dep-planner", "dep-fixer"),
                workflows("disabled_manually"), 4, CONTROL, Set.of());
        var workers = build(request("dep", null, null, null), stale).get("worker_workflows");
        assertEquals("worker workflow disabled", workers.get(1).get("skip_reason").asText());
        OrchestratorEvidence missing = new OrchestratorEvidence(INVENTORY, "", List.of("dep-planner", "dep-fixer"),
                List.of(), 4, CONTROL, Set.of());
        ObjectNode record = build(request("dep", null, null, null), missing);
        assertEquals("worker workflow unavailable", record.get("worker_workflows").get(0).get("skip_reason").asText());
        assertEquals(0, record.get("effective_max_repos").asInt());
    }

    @Test
    void candidatesCarryTheirOwnEffectiveMode() {
        ObjectNode record = build(request("dep", null, null, null), evidence(INVENTORY, 4));
        assertEquals("review", record.get("candidate_repositories").get(0).get("safe_output_mode").asText());
        assertEquals("live", record.get("candidate_repositories").get(1).get("safe_output_mode").asText());
        ObjectNode lowered = build(request("dep", "review", null, null), evidence(INVENTORY, 4));
        assertEquals("review", lowered.get("candidate_repositories").get(1).get("safe_output_mode").asText());
        assertEquals("review", lowered.get("safe_output_mode").asText());
    }

    @Test
    void denialsWriteStableReasonAndNoCandidates() {
        ObjectNode undeclared = build(request("ghost", null, null, null), evidence(INVENTORY, 4));
        assertFalse(undeclared.get("authorized").asBoolean());
        assertEquals("campaign-undeclared", undeclared.get("reason").asText());
        assertEquals(0, undeclared.get("candidate_repositories").size());
        assertEquals(0, undeclared.get("worker_workflows").size());
        assertEquals(0, undeclared.get("effective_max_repos").asInt());
        assertEquals("campaign-disabled", build(request("paused", null, null, null), evidence(INVENTORY, 4))
                .get("reason").asText());
        assertFalse(undeclared.has("inventory_version"));
    }

    @Test
    void missingInventoryEvidenceBlocksActivationInsteadOfInferringASet() {
        OrchestratorEvidence unavailable = new OrchestratorEvidence(null, "rate limited",
                List.of("dep-planner"), workflows("active"), 4, CONTROL, Set.of());
        ObjectNode record = build(request("dep", null, null, null), unavailable);
        assertTrue(record.get("authorized").asBoolean());
        assertEquals("inventory-unavailable", record.get("reason").asText());
        assertFalse(record.get("activation_ready").asBoolean());
        assertEquals("incomplete", record.get("inventory_status").asText());
        assertEquals(0, record.get("candidate_repositories").size());
        assertEquals(0, record.get("effective_max_repos").asInt());
        assertEquals("rate limited", record.get("repo_error").asText());
    }

    @Test
    void emptyBatchIsNoopNotActivation() {
        ObjectNode record = build(request("dep", null, null, null), evidence(List.of(), 4));
        assertEquals("no-admitted-candidates", record.get("reason").asText());
        assertFalse(record.get("activation_ready").asBoolean());
        assertEquals("complete", record.get("inventory_status").asText());
        assertEquals(0, record.get("effective_max_repos").asInt());
    }

    @Test
    void outOfScopeInventoryOrDestinationAndWideningFailClosed() {
        assertThrows(PolicyException.class, () -> build(request("dep", null, null, null),
                evidence(List.of(repo(1, "evil/web")), 4)));
        OrchestratorEvidence foreignDestination = new OrchestratorEvidence(INVENTORY, "", List.of("dep-planner"),
                workflows("active"), 4, "evil/review", Set.of("evil/review"));
        assertThrows(PolicyException.class, () -> build(request("dep", "review", null, null), foreignDestination));
        assertThrows(PolicyException.class, () -> build(request("dep", null, 11, null), evidence(INVENTORY, 4)));
        assertThrows(PolicyException.class, () -> build(request("dep", "debug", null, null), evidence(INVENTORY, 4)));
    }

    @Test
    void nonCentralReviewDestinationMustBeVerifiedPrivate() {
        OrchestratorEvidence unverified = new OrchestratorEvidence(INVENTORY, "", List.of("dep-planner"),
                workflows("active"), 4, "acme/review", Set.of());
        assertThrows(PolicyException.class, () -> build(request("dep", "review", null, null), unverified));
        OrchestratorEvidence verified = new OrchestratorEvidence(INVENTORY, "", List.of("dep-planner"),
                workflows("active"), 4, "acme/review", Set.of("ACME/review"));
        assertEquals("acme/review", build(request("dep", "review", null, null), verified)
                .get("safe_output_repo").asText());
    }

    @Test
    void malformedEvidenceAndRequestsFailClosed() {
        assertThrows(PolicyException.class, () -> build(request("dep", null, null, null), evidence(INVENTORY, 0)));
        assertThrows(PolicyException.class, () -> build(request("dep", null, null, null), evidence(INVENTORY, 1001)));
        assertThrows(PolicyException.class, () -> build(request("dep", null, null, null),
                new OrchestratorEvidence(INVENTORY, "", List.of(), workflows("active"), 4, CONTROL, Set.of())));
        assertThrows(PolicyException.class, () -> build(request("dep", null, null, null),
                new OrchestratorEvidence(INVENTORY, "", List.of("Bad_Slug"), workflows("active"), 4, CONTROL, Set.of())));
        assertThrows(PolicyException.class, () -> OrchestratorPrecompute.build(POLICY, request("dep", null, null, null),
                evidence(INVENTORY, 4), "short", CLOCK));
        ResolutionRequest worker = new ResolutionRequest(Role.WORKER, CONTROL, "dep", "planner", "acme/web", null,
                null, null);
        assertThrows(PolicyException.class, () -> build(worker, evidence(INVENTORY, 4)));
    }
}
