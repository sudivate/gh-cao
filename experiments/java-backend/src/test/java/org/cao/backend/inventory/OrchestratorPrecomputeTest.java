package org.cao.backend.inventory;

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
import java.util.Map;
import java.util.concurrent.atomic.AtomicInteger;
import org.cao.backend.policy.ControlPolicy;
import org.cao.backend.policy.PolicyException;
import org.cao.backend.policy.PolicyParser;
import org.cao.backend.policy.ResolutionRequest;
import org.cao.backend.policy.Role;
import org.junit.jupiter.api.Test;

class OrchestratorPrecomputeTest {
    private static final String CONTROL = "acme/control";
    private static final String SHA = "0123456789abcdef0123456789abcdef01234567";
    private static final Clock CLOCK = Clock.fixed(Instant.parse("2026-01-02T03:04:05Z"), ZoneOffset.UTC);
    private static final ResolutionRequest ORCHESTRATOR =
            new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dep", null, null, null, null, null);
    private static final String WORKERS = "\"workers\":{\"planner\":{\"workflow\":\"dep-planner\",\"max-mode\":\"review\"},"
            + "\"fixer\":{\"workflow\":\"dep-fixer\",\"enabled\":false}}";
    private static final Map<String, String> ACTIVE = Map.of("dep-planner", "active", "dep-fixer", "active");

    private static ControlPolicy policy(String controlPlaneExtras, String campaign) {
        String json = "{\"version\":1,\"control-plane\":{" + controlPlaneExtras
                + "\"campaigns\":{\"dep\":" + campaign + "}}}";
        return PolicyParser.parse(json.getBytes(StandardCharsets.UTF_8));
    }

    private static Repository repo(long id, String name) {
        return new Repository(id, name, false, false, true, "2026-01-01T00:00:00Z", "main");
    }

    private static RepositoryInventory fixed(List<Repository> repositories, boolean truncated) {
        return query -> new RepositoryInventory.Result(repositories, "organization", truncated);
    }

    private static OrchestratorPrecompute.Inputs inputs(int dispatchMax, Map<String, String> states) {
        return new OrchestratorPrecompute.Inputs(SHA, List.of("dep-planner", "dep-fixer"), states, dispatchMax, CONTROL);
    }

    private static JsonNode build(ControlPolicy p, ResolutionRequest request, OrchestratorPrecompute.Inputs inputs,
            RepositoryInventory inventory) {
        return OrchestratorPrecompute.build(p, request, inputs, inventory, CLOCK);
    }

    @Test
    void authorizedRecordCarriesRoleSpecificFieldsAndCaps() {
        ControlPolicy p = policy("", "{\"mode\":\"live\",\"max-repositories\":10,\"rollout-percent\":50," + WORKERS + "}");
        List<Repository> repositories = List.of(repo(1, "acme/a"), repo(2, "acme/b"), repo(3, "acme/c"), repo(4, "acme/d"));
        JsonNode record = build(p, ORCHESTRATOR, inputs(4, ACTIVE), fixed(repositories, false));
        assertTrue(record.get("authorized").asBoolean());
        assertEquals("orchestrator", record.get("control_role").asText());
        assertEquals(SHA, record.get("workflow_sha").asText());
        assertEquals(p.digest(), record.get("policy_sha256").asText());
        assertEquals("2026-01-02T03:04:05Z", record.get("resolved_at").asText());
        assertEquals(4, record.get("inventory_repository_count").asInt());
        assertEquals("complete", record.get("inventory_status").asText());
        assertTrue(record.get("batch_id").asText().endsWith(":cell-0-of-1:batch-0-of-1"));
        assertEquals(4, record.get("candidate_repositories").size());
        // 4 candidates at 50% -> 2; one eligible worker per target (fixer is disabled) -> dispatch cap 4.
        assertEquals(2, record.get("effective_max_repos").asInt());
        assertEquals(10, record.get("max_repos").asInt());
        assertEquals("live", record.get("safe_output_mode").asText());
        assertEquals(CONTROL, record.get("safe_output_repo").asText());
        assertEquals(CONTROL, record.get("policy_source").get("repository").asText());
        assertEquals(SHA, record.get("policy_source").get("sha").asText());
    }

    @Test
    void workerEligibilityReportsSkipReasons() {
        ControlPolicy p = policy("", "{" + WORKERS + "}");
        OrchestratorPrecompute.Inputs inputs = new OrchestratorPrecompute.Inputs(SHA,
                List.of("dep-planner", "dep-fixer", "dep-ghost"),
                Map.of("dep-planner", "disabled_manually", "dep-fixer", "active"), 2, CONTROL);
        JsonNode record = build(p, ORCHESTRATOR, inputs, fixed(List.of(repo(1, "acme/a")), false));
        JsonNode workers = record.get("worker_workflows");
        assertEquals("worker workflow disabled", workers.get(0).get("skip_reason").asText());
        assertEquals("worker disabled by control-plane policy", workers.get(1).get("skip_reason").asText());
        assertEquals("worker is not part of installed campaign", workers.get(2).get("skip_reason").asText());
        assertFalse(workers.get(0).get("eligible").asBoolean());
        assertEquals("review", workers.get(0).get("max_mode").asText());
        // No eligible worker: the dispatch cap is zero, so nothing may be dispatched.
        assertEquals(0, record.get("effective_max_repos").asInt());
    }

    @Test
    void missingWorkflowIsUnavailableNotEligible() {
        ControlPolicy p = policy("", "{" + WORKERS + "}");
        JsonNode record = build(p, ORCHESTRATOR, inputs(1, Map.of()), fixed(List.of(repo(1, "acme/a")), false));
        assertEquals("worker workflow unavailable", record.get("worker_workflows").get(0).get("skip_reason").asText());
        assertEquals(0, record.get("effective_max_repos").asInt());
    }

    @Test
    void dispatchMaximumBoundsRepositoriesPerEligibleWorker() {
        String both = "\"workers\":{\"planner\":{\"workflow\":\"dep-planner\"},\"fixer\":{\"workflow\":\"dep-fixer\"}}";
        ControlPolicy p = policy("", "{\"max-repositories\":100," + both + "}");
        JsonNode record = build(p, ORCHESTRATOR, inputs(5, ACTIVE),
                fixed(List.of(repo(1, "acme/a"), repo(2, "acme/b"), repo(3, "acme/c")), false));
        // Two workers per target and five dispatches allow floor(5 / 2) = 2 repositories.
        assertEquals(2, record.get("effective_max_repos").asInt());
    }

    @Test
    void cellAndBatchPolicyPartitionTheInventory() {
        ControlPolicy p = policy("\"inventory\":{\"cell-count\":2,\"cell-index\":1,\"batch-size\":2,\"batch-index\":1},",
                "{\"max-repositories\":10," + WORKERS + "}");
        List<Repository> repositories = List.of(repo(1, "acme/a"), repo(3, "acme/c"), repo(5, "acme/e"), repo(2, "acme/b"));
        JsonNode record = build(p, ORCHESTRATOR, inputs(2, ACTIVE), fixed(repositories, false));
        assertEquals(3, record.get("cell_repository_count").asInt());
        assertEquals(2, record.get("batch_count").asInt());
        assertEquals(1, record.get("candidate_repositories").size());
        assertEquals("acme/e", record.get("candidate_repositories").get(0).get("full_name").asText());
    }

    @Test
    void targetPolicyAndRequestNarrowCandidateMode() {
        ControlPolicy p = policy("", "{\"mode\":\"review\",\"max-repositories\":10,"
                + "\"targets\":{\"ACME/a\":{\"mode\":\"live\"}}," + WORKERS + "}");
        List<Repository> repositories = List.of(repo(1, "acme/a"), repo(2, "acme/b"));
        JsonNode record = build(p, ORCHESTRATOR, inputs(2, ACTIVE), fixed(repositories, false));
        assertEquals("live", record.get("candidate_repositories").get(0).get("safe_output_mode").asText());
        assertEquals("review", record.get("candidate_repositories").get(1).get("safe_output_mode").asText());
        ResolutionRequest narrowed =
                new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dep", null, null, "review", null, null);
        JsonNode lowered = build(p, narrowed, inputs(2, ACTIVE), fixed(repositories, false));
        assertEquals("review", lowered.get("candidate_repositories").get(0).get("safe_output_mode").asText());
    }

    @Test
    void outOfScopeRepositoriesAreNeverCandidates() {
        ControlPolicy p = policy("\"scope\":{\"allowed-owners\":[\"acme\"],\"allowed-repositories\":[\"acme/a\"]},",
                "{\"max-repositories\":10," + WORKERS + "}");
        List<Repository> repositories = List.of(repo(1, "acme/a"), repo(2, "acme/b"), repo(3, "other/c"));
        JsonNode record = build(p, ORCHESTRATOR, inputs(2, ACTIVE), fixed(repositories, false));
        assertEquals(1, record.get("inventory_repository_count").asInt());
        assertEquals("acme/a", record.get("candidate_repositories").get(0).get("full_name").asText());
    }

    @Test
    void inventoryQueryUsesControlOwnerAndExactScopedRepositories() {
        ControlPolicy p = policy("\"scope\":{\"allowed-repositories\":[\"acme/a\"]},", "{" + WORKERS + "}");
        AtomicInteger calls = new AtomicInteger();
        RepositoryInventory inventory = query -> {
            calls.incrementAndGet();
            assertEquals("acme", query.owner());
            assertEquals(List.of("acme/a"), query.repositories());
            assertEquals(1000, query.limit());
            return new RepositoryInventory.Result(List.of(repo(1, "acme/a")), "allowed_repos", false);
        };
        JsonNode record = build(p, ORCHESTRATOR, inputs(2, ACTIVE), inventory);
        assertEquals(1, calls.get());
        assertEquals("allowed_repos", record.get("repo_source").asText());
    }

    @Test
    void truncatedOrFailedInventoryFailsClosed() {
        ControlPolicy p = policy("", "{" + WORKERS + "}");
        InventoryUnavailableException truncated = assertThrows(InventoryUnavailableException.class,
                () -> build(p, ORCHESTRATOR, inputs(2, ACTIVE), fixed(List.of(repo(1, "acme/a")), true)));
        assertEquals("inventory-truncated", truncated.code());
        RepositoryInventory failing = query -> {
            throw new InventoryUnavailableException("provider unavailable", "inventory-unavailable");
        };
        assertThrows(InventoryUnavailableException.class, () -> build(p, ORCHESTRATOR, inputs(2, ACTIVE), failing));
        ControlPolicy tight = policy("\"inventory\":{\"max-scan-repositories\":1},", "{" + WORKERS + "}");
        assertThrows(InventoryUnavailableException.class, () -> build(tight, ORCHESTRATOR, inputs(2, ACTIVE),
                fixed(List.of(repo(1, "acme/a"), repo(2, "acme/b")), false)));
    }

    @Test
    void denialReadsNoInventoryAndHasNoCandidates() {
        ControlPolicy p = policy("", "{\"enabled\":false," + WORKERS + "}");
        RepositoryInventory forbidden = query -> {
            throw new AssertionError("inventory must not be read for a denied run");
        };
        JsonNode record = build(p, ORCHESTRATOR, inputs(2, ACTIVE), forbidden);
        assertFalse(record.get("authorized").asBoolean());
        assertEquals("campaign-disabled", record.get("reason").asText());
        assertEquals(0, record.get("candidate_repositories").size());
        assertEquals(0, record.get("worker_workflows").size());
        assertEquals(0, record.get("effective_max_repos").asInt());
        ResolutionRequest unknown =
                new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "ghost", null, null, null, null, null);
        assertEquals("campaign-undeclared", build(p, unknown, inputs(2, ACTIVE), forbidden).get("reason").asText());
    }

    @Test
    void invalidInputsAreFatal() {
        ControlPolicy p = policy("", "{" + WORKERS + "}");
        RepositoryInventory empty = fixed(List.of(), false);
        List<String> planner = List.of("dep-planner");
        assertThrows(PolicyException.class, () -> build(p, ORCHESTRATOR,
                new OrchestratorPrecompute.Inputs("abc", planner, ACTIVE, 1, CONTROL), empty));
        assertThrows(PolicyException.class, () -> build(p, ORCHESTRATOR,
                new OrchestratorPrecompute.Inputs(SHA, planner, ACTIVE, 0, CONTROL), empty));
        assertThrows(PolicyException.class, () -> build(p, ORCHESTRATOR,
                new OrchestratorPrecompute.Inputs(SHA, List.of(), ACTIVE, 1, CONTROL), empty));
        assertThrows(PolicyException.class, () -> build(p, ORCHESTRATOR,
                new OrchestratorPrecompute.Inputs(SHA, planner, ACTIVE, 1, "other/review"), empty));
        assertThrows(PolicyException.class, () -> build(p, ORCHESTRATOR,
                new OrchestratorPrecompute.Inputs(SHA, planner, ACTIVE, 1, "bad"), empty));
        ResolutionRequest worker =
                new ResolutionRequest(Role.WORKER, CONTROL, "dep", "planner", "acme/a", null, null, null);
        assertThrows(PolicyException.class, () -> build(p, worker, inputs(1, ACTIVE), empty));
        ResolutionRequest widening =
                new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dep", null, null, "live", null, null);
        assertThrows(PolicyException.class, () -> build(p, widening, inputs(1, ACTIVE), empty));
    }

    @Test
    void emptyAdmittedBatchIsExplicit() {
        ControlPolicy p = policy("", "{" + WORKERS + "}");
        JsonNode record = build(p, ORCHESTRATOR, inputs(2, ACTIVE), fixed(List.of(), false));
        assertEquals(0, record.get("candidate_repositories").size());
        assertEquals(0, record.get("effective_max_repos").asInt());
        assertEquals("complete", record.get("inventory_status").asText());
        assertEquals(0, record.get("batch_count").asInt());
    }

    @Test
    void parsedInventoryDefaultsAndBounds() {
        assertEquals(ControlPolicy.Inventory.defaults(), policy("", "{}").inventory());
        for (String bad : List.of(
                "{\"cell-count\":2,\"cell-index\":2}", "{\"cell-count\":1001}", "{\"batch-size\":0}",
                "{\"batch-index\":-1}", "{\"max-scan-repositories\":100001}", "{\"unknown\":1}", "[]")) {
            assertThrows(PolicyException.class, () -> policy("\"inventory\":" + bad + ",", "{}"), bad);
        }
    }
}
