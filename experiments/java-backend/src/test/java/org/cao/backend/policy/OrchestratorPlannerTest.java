package org.cao.backend.policy;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.List;
import org.cao.backend.inventory.InventorySource;
import org.cao.backend.inventory.InventoryUnavailableException;
import org.cao.backend.inventory.RepositoryMetadata;
import org.cao.backend.inventory.WorkflowCatalog;
import org.junit.jupiter.api.Test;

/** Uses in-memory contract fakes: these prove the record logic, not GitHub or database parity. */
class OrchestratorPlannerTest {
    private static final String CONTROL = "acme/control";
    private static final String SHA = "0123456789abcdef0123456789abcdef01234567";
    private static final Clock CLOCK = Clock.fixed(Instant.parse("2026-01-02T03:04:05Z"), ZoneOffset.UTC);

    private static RepositoryMetadata repo(long id, String name) {
        return new RepositoryMetadata(id, name, false, false, true, "2026-01-01T00:00:00Z", "main");
    }

    private static final List<RepositoryMetadata> REPOS = List.of(
            repo(1, "acme/a"), repo(2, "acme/b"), repo(3, "acme/c"), repo(4, "acme/d"), repo(5, "acme/e"));

    private static final WorkflowCatalog CATALOG = control -> List.of(
            new WorkflowCatalog.Entry(11, "Planner", ".github/workflows/dep-planner.lock.yml", "active"),
            new WorkflowCatalog.Entry(12, "Paused", ".github/workflows/dep-paused.lock.yml", "disabled_manually"),
            new WorkflowCatalog.Entry(13, "Off", ".github/workflows/dep-off.lock.yml", "active"));

    private static ControlPolicy policy(String control) {
        return PolicyParser.parse(("{\"version\":1,\"control-plane\":" + control + "}").getBytes(StandardCharsets.UTF_8));
    }

    private static final String CAMPAIGN = "\"campaigns\":{\"dep\":{\"mode\":\"review\",\"max-repositories\":4,"
            + "\"targets\":{\"acme/b\":{\"mode\":\"live\"}},\"workers\":{"
            + "\"planner\":{\"workflow\":\"dep-planner\"},\"paused\":{\"workflow\":\"dep-paused\"},"
            + "\"off\":{\"workflow\":\"dep-off\",\"enabled\":false},\"absent\":{\"workflow\":\"dep-absent\"}}}}";

    private static final ResolutionRequest REQUEST =
            new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dep", null, null, null, null, null);

    private static ObjectNode plan(ControlPolicy policy, ResolutionRequest request, InventorySource source,
            List<String> workflows, int dispatchMax) {
        Resolution resolution = PolicyResolver.resolve(policy, request);
        return new OrchestratorPlanner(source, CATALOG, CLOCK).plan(policy, request, resolution,
                new OrchestratorPlanner.Input(SHA, workflows, dispatchMax, CONTROL));
    }

    private static InventorySource fixed() {
        return query -> new InventorySource.Result("organization", REPOS);
    }

    @Test
    void recordCarriesRequiredOrchestratorFieldsAndWorkerSkipReasons() {
        ControlPolicy p = policy("{" + CAMPAIGN + "}");
        ObjectNode record = plan(p, REQUEST, fixed(),
                List.of("dep-planner", "dep-paused", "dep-off", "dep-absent", "dep-unknown"), 10);
        assertTrue(record.get("authorized").asBoolean());
        assertEquals("orchestrator", record.get("control_role").asText());
        assertEquals(SHA, record.get("workflow_sha").asText());
        assertEquals(p.digest(), record.get("policy_sha256").asText());
        assertEquals("2026-01-02T03:04:05Z", record.get("resolved_at").asText());
        assertTrue(record.get("inventory_version").asText().startsWith("sha256:"));
        assertEquals(5, record.get("total_repositories_scanned").asInt());
        assertEquals("", record.get("repo_error").asText());
        assertEquals("organization", record.get("repo_source").asText());
        assertEquals(CONTROL, record.get("policy_source").get("repository").asText());
        assertEquals(SHA, record.get("policy_source").get("sha").asText());
        JsonNode workers = record.get("worker_workflows");
        assertTrue(workers.get(0).get("eligible").asBoolean());
        assertEquals("planner", workers.get(0).get("worker").asText());
        assertEquals("worker workflow disabled", workers.get(1).get("skip_reason").asText());
        assertEquals("worker disabled by control-plane policy", workers.get(2).get("skip_reason").asText());
        assertEquals("worker workflow unavailable", workers.get(3).get("skip_reason").asText());
        assertEquals("worker is not part of installed campaign", workers.get(4).get("skip_reason").asText());
        assertFalse(workers.get(4).get("eligible").asBoolean());
    }

    @Test
    void effectiveCapIsLeastOfPolicyRolloutAndDispatchShare() {
        ControlPolicy p = policy("{" + CAMPAIGN + "}");
        assertEquals(4, plan(p, REQUEST, fixed(), List.of("dep-planner"), 10).get("effective_max_repos").asInt());
        ResolutionRequest rollout = new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dep", null, null, null, null, 40);
        assertEquals(2, plan(p, rollout, fixed(), List.of("dep-planner"), 10).get("effective_max_repos").asInt());
        ResolutionRequest lower = new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dep", null, null, null, 1, null);
        assertEquals(1, plan(p, lower, fixed(), List.of("dep-planner"), 10).get("effective_max_repos").asInt());
        assertEquals(3, plan(p, REQUEST, fixed(), List.of("dep-planner"), 3).get("effective_max_repos").asInt());
        assertEquals(1, plan(p, REQUEST, fixed(), List.of("dep-planner", "dep-paused", "dep-planner"), 3)
                .get("effective_max_repos").asInt());
    }

    @Test
    void noEligibleWorkerMeansNothingMayBeDispatched() {
        ControlPolicy p = policy("{" + CAMPAIGN + "}");
        ObjectNode record = plan(p, REQUEST, fixed(), List.of("dep-off", "dep-paused"), 5);
        assertEquals(0, record.get("effective_max_repos").asInt());
        assertEquals(5, record.get("candidate_repositories").size());
    }

    @Test
    void candidatesCarryTargetModeAndRequestCanOnlyLowerIt() {
        ControlPolicy p = policy("{" + CAMPAIGN + "}");
        ObjectNode record = plan(p, REQUEST, fixed(), List.of("dep-planner"), 10);
        assertEquals("review", record.get("candidate_repositories").get(0).get("safe_output_mode").asText());
        assertEquals("live", record.get("candidate_repositories").get(1).get("safe_output_mode").asText());
        assertEquals(CONTROL, record.get("safe_output_repo").asText());
        ResolutionRequest lowered = new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dep", null, null, "review", null, null);
        assertEquals("review", plan(p, lowered, fixed(), List.of("dep-planner"), 10)
                .get("candidate_repositories").get(1).get("safe_output_mode").asText());
    }

    @Test
    void cellAndBatchSelectionComeFromInventoryPolicy() {
        ControlPolicy p = policy("{\"inventory\":{\"cell-count\":2,\"cell-index\":1,\"batch-size\":2,\"batch-index\":1},"
                + CAMPAIGN + "}");
        ObjectNode record = plan(p, REQUEST, fixed(), List.of("dep-planner"), 10);
        assertEquals(3, record.get("cell_repository_count").asInt());
        assertEquals(2, record.get("batch_count").asInt());
        assertEquals(List.of("acme/e"), OrchestratorPlanner.names(record));
        assertTrue(record.get("batch_id").asText().endsWith(":cell-1-of-2:batch-1-of-2"));
        ControlPolicy outOfRange = policy("{\"inventory\":{\"batch-index\":9}," + CAMPAIGN + "}");
        assertThrows(InventoryUnavailableException.class,
                () -> plan(outOfRange, REQUEST, fixed(), List.of("dep-planner"), 10));
    }

    @Test
    void inventoryQueryIsBoundedAndScopedToEnrolledRepositories() {
        ControlPolicy p = policy("{\"scope\":{\"allowed-repositories\":[\"acme/a\",\"acme/b\"]},"
                + "\"inventory\":{\"max-scan-repositories\":7}," + CAMPAIGN + "}");
        InventorySource source = query -> {
            assertEquals(List.of("acme/a", "acme/b"), query.allowedRepositories());
            assertEquals(7, query.maxScan());
            return new InventorySource.Result("allowed_repos", REPOS.subList(0, 2));
        };
        ObjectNode record = plan(p, REQUEST, source, List.of("dep-planner"), 10);
        assertEquals("allowed_repos", record.get("repo_source").asText());
        assertEquals(List.of("acme/a", "acme/b"), OrchestratorPlanner.names(record));
    }

    @Test
    void outOfScopeInventoryAndSourceFailuresFailClosed() {
        ControlPolicy p = policy("{\"scope\":{\"allowed-repositories\":[\"acme/a\"]}," + CAMPAIGN + "}");
        assertThrows(PolicyException.class, () -> plan(p, REQUEST, fixed(), List.of("dep-planner"), 10));
        InventorySource failing = query -> {
            throw new InventoryUnavailableException("unavailable");
        };
        ControlPolicy open = policy("{" + CAMPAIGN + "}");
        assertThrows(InventoryUnavailableException.class,
                () -> plan(open, REQUEST, failing, List.of("dep-planner"), 10));
        InventorySource oversized = query -> new InventorySource.Result("organization", REPOS);
        ControlPolicy small = policy("{\"inventory\":{\"max-scan-repositories\":2}," + CAMPAIGN + "}");
        assertThrows(InventoryUnavailableException.class,
                () -> plan(small, REQUEST, oversized, List.of("dep-planner"), 10));
        ControlPolicy tooManyAllowed = policy("{\"scope\":{\"allowed-repositories\":[\"acme/a\",\"acme/b\"]},"
                + "\"inventory\":{\"max-scan-repositories\":1}," + CAMPAIGN + "}");
        assertThrows(PolicyException.class, () -> plan(tooManyAllowed, REQUEST, fixed(), List.of("dep-planner"), 10));
    }

    @Test
    void invalidInputsAreRejectedBeforeAnyInventoryRead() {
        ControlPolicy p = policy("{" + CAMPAIGN + "}");
        InventorySource forbidden = query -> {
            throw new AssertionError("inventory must not be read");
        };
        Resolution resolution = PolicyResolver.resolve(p, REQUEST);
        OrchestratorPlanner planner = new OrchestratorPlanner(forbidden, CATALOG, CLOCK);
        assertThrows(PolicyException.class, () -> planner.plan(p, REQUEST, resolution,
                new OrchestratorPlanner.Input("abc", List.of("dep-planner"), 1, CONTROL)));
        assertThrows(PolicyException.class, () -> planner.plan(p, REQUEST, resolution,
                new OrchestratorPlanner.Input(SHA, List.of(), 1, CONTROL)));
        assertThrows(PolicyException.class, () -> planner.plan(p, REQUEST, resolution,
                new OrchestratorPlanner.Input(SHA, List.of("dep-planner"), 0, CONTROL)));
        assertThrows(PolicyException.class, () -> planner.plan(p, REQUEST, resolution,
                new OrchestratorPlanner.Input(SHA, List.of("dep-planner"), 1, "other/review")));
        assertThrows(PolicyException.class, () -> planner.plan(p, REQUEST, resolution,
                new OrchestratorPlanner.Input(SHA, List.of("dep-planner"), 1, "evil/review")));
        Resolution denied = PolicyResolver.resolve(p,
                new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "nope", null, null, null, null, null));
        assertThrows(PolicyException.class, () -> planner.plan(p, REQUEST, denied,
                new OrchestratorPlanner.Input(SHA, List.of("dep-planner"), 1, CONTROL)));
    }

    @Test
    void deniedOrchestratorRecordHasNoCandidatesAndAuthorizedOneIsNotBuiltWithoutInventory() {
        ControlPolicy p = policy("{" + CAMPAIGN + "}");
        Resolution denied = PolicyResolver.resolve(p,
                new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "nope", null, null, null, null, null));
        ObjectNode record = EffectiveRecord.build(p, denied, null, SHA, CLOCK);
        assertFalse(record.get("authorized").asBoolean());
        assertEquals("campaign-undeclared", record.get("reason").asText());
        assertEquals("orchestrator", record.get("control_role").asText());
        assertEquals("", record.get("worker").asText());
        assertEquals(0, record.get("candidate_repositories").size());
        Resolution ok = PolicyResolver.resolve(p, REQUEST);
        assertThrows(PolicyException.class, () -> EffectiveRecord.build(p, ok, null, SHA, CLOCK));
    }
}
