package org.cao.backend.inventory;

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
import org.cao.backend.policy.ControlPolicy;
import org.cao.backend.policy.PolicyException;
import org.cao.backend.policy.PolicyParser;
import org.cao.backend.policy.ResolutionRequest;
import org.cao.backend.policy.Role;
import org.junit.jupiter.api.Test;

class OrchestratorRecordTest {
    private static final String CONTROL = "acme/control";
    private static final String SHA = "0123456789abcdef0123456789abcdef01234567";
    private static final Clock CLOCK = Clock.fixed(Instant.parse("2026-01-02T03:04:05.678Z"), ZoneOffset.UTC);
    private static final String BODY = """
            "campaigns":{"dep":{"mode":"live","max-repositories":3,"rollout-percent":50,
              "targets":{"acme/web":{"mode":"review"}},
              "workers":{"planner":{"workflow":"dep-planner"},"off":{"workflow":"dep-off","enabled":false},
                         "gone":{"workflow":"dep-gone"}}}}""";

    private static ControlPolicy policy(String extra) {
        return PolicyParser.parse(("{\"version\":1,\"control-plane\":{" + extra + BODY + "}}")
                .getBytes(StandardCharsets.UTF_8));
    }

    private static RepositoryRecord repo(long id, String name) {
        return new RepositoryRecord(id, name, false, false, false, null, "main");
    }

    private static final List<RepositoryRecord> REPOS = List.of(
            repo(1, "acme/web"), repo(2, "acme/api"), repo(3, "acme/docs"), repo(4, "acme/infra"));
    private static final List<WorkerCandidate> WORKERS = List.of(
            new WorkerCandidate("dep-planner", new WorkerCandidate.Observed(11, "Planner", ".github/workflows/dep-planner.lock.yml", "active")),
            new WorkerCandidate("dep-off", new WorkerCandidate.Observed(12, "Off", ".github/workflows/dep-off.lock.yml", "active")),
            new WorkerCandidate("dep-gone", null),
            new WorkerCandidate("dep-stray", new WorkerCandidate.Observed(13, "Stray", "x", "active")));
    private static final ResolutionRequest REQUEST =
            new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dep", null, null, null, null, null);

    private static ObjectNode build(ControlPolicy p, ResolutionRequest r, List<RepositoryRecord> repos,
            List<WorkerCandidate> workers, String destination, Boolean priv) {
        return OrchestratorRecord.build(p, r, repos, workers, 10, destination, priv, SHA, CLOCK);
    }

    @Test
    void recordCarriesInventoryProvenanceCapsAndWorkerEligibility() {
        ObjectNode record = build(policy(""), REQUEST, REPOS, WORKERS, CONTROL, null);
        assertTrue(record.get("authorized").asBoolean());
        assertEquals("orchestrator", record.get("control_role").asText());
        assertEquals(4, record.get("inventory_repository_count").asInt());
        assertEquals(50, record.get("rollout_percent").asInt());
        // 4 candidates at 50% -> 2, policy cap 3, one eligible worker with dispatch 10 -> 10
        assertEquals(2, record.get("effective_max_repos").asInt());
        assertEquals("2026-01-02T03:04:05Z", record.get("resolved_at").asText());
        assertEquals("organization", record.get("repo_source").asText());
        assertTrue(record.get("batch_id").asText().endsWith(":cell-0-of-1:batch-0-of-1"));
        assertEquals("review", record.get("candidate_repositories").get(0).get("safe_output_mode").asText());
        assertEquals("live", record.get("candidate_repositories").get(1).get("safe_output_mode").asText());
        var workers = record.get("worker_workflows");
        assertTrue(workers.get(0).get("eligible").asBoolean());
        assertEquals("worker disabled by control-plane policy", workers.get(1).get("skip_reason").asText());
        assertEquals("worker workflow unavailable", workers.get(2).get("skip_reason").asText());
        assertEquals("worker is not part of installed campaign", workers.get(3).get("skip_reason").asText());
        assertFalse(workers.get(3).get("eligible").asBoolean());
    }

    @Test
    void noEligibleWorkerMeansNothingMayBeDispatched() {
        List<WorkerCandidate> none = List.of(new WorkerCandidate("dep-gone", null));
        assertEquals(0, build(policy(""), REQUEST, REPOS, none, CONTROL, null).get("effective_max_repos").asInt());
    }

    @Test
    void cellsPartitionCandidatesDeterministically() {
        ControlPolicy p = policy("\"inventory\":{\"cell-count\":2,\"cell-index\":1},");
        ObjectNode record = build(p, REQUEST, REPOS, WORKERS, CONTROL, null);
        assertEquals(2, record.get("cell_repository_count").asInt());
        assertEquals("acme/web", record.get("candidate_repositories").get(0).get("full_name").asText());
        assertEquals("acme/docs", record.get("candidate_repositories").get(1).get("full_name").asText());
    }

    @Test
    void denialYieldsEmptyRecordWithoutTouchingEvidence() {
        ResolutionRequest unknown =
                new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "nope", null, null, null, null, null);
        ObjectNode record = build(policy(""), unknown, null, null, null, null);
        assertFalse(record.get("authorized").asBoolean());
        assertEquals("campaign-undeclared", record.get("reason").asText());
        assertEquals(0, record.get("candidate_repositories").size());
        assertEquals(0, record.get("effective_max_repos").asInt());
    }

    @Test
    void missingOrOversizedInventoryFailsClosed() {
        assertThrows(PolicyException.class, () -> build(policy(""), REQUEST, null, WORKERS, CONTROL, null));
        ControlPolicy small = policy("\"inventory\":{\"max-scan-repositories\":3},");
        assertThrows(PolicyException.class, () -> build(small, REQUEST, REPOS, WORKERS, CONTROL, null));
    }

    @Test
    void outOfScopeInventoryEntryFailsClosed() {
        List<RepositoryRecord> foreign = List.of(repo(1, "acme/web"), repo(9, "other/secret"));
        assertThrows(PolicyException.class, () -> build(policy(""), REQUEST, foreign, WORKERS, CONTROL, null));
    }

    @Test
    void enrolledRepositoryMissingFromEvidenceFailsClosed() {
        ControlPolicy p = policy("\"scope\":{\"allowed-repositories\":[\"acme/web\",\"acme/api\"]},");
        assertThrows(PolicyException.class,
                () -> build(p, REQUEST, List.of(repo(1, "acme/web")), WORKERS, CONTROL, null));
        assertThrows(PolicyException.class, () -> build(p, REQUEST, REPOS, WORKERS, CONTROL, null));
        ObjectNode ok = build(p, REQUEST, List.of(repo(1, "acme/web"), repo(2, "acme/api")), WORKERS, CONTROL, null);
        assertEquals("allowed_repos", ok.get("repo_source").asText());
    }

    @Test
    void wideningRequestsAndDebugAreRejected() {
        ControlPolicy p = policy("");
        assertThrows(PolicyException.class, () -> build(p, new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dep",
                null, null, null, 4, null), REPOS, WORKERS, CONTROL, null));
        assertThrows(PolicyException.class, () -> build(p, new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dep",
                null, null, "debug", null, null), REPOS, WORKERS, CONTROL, null));
        ObjectNode narrowed = build(p, new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dep",
                null, null, "review", 1, 25), REPOS, WORKERS, CONTROL, null);
        assertEquals(1, narrowed.get("effective_max_repos").asInt());
        assertEquals("review", narrowed.get("candidate_repositories").get(1).get("safe_output_mode").asText());
    }

    @Test
    void reviewDestinationNeedsControlRepositoryOrPrivateEvidenceWithinScope() {
        ControlPolicy review = PolicyParser.parse(("{\"version\":1,\"control-plane\":{"
                + BODY.replace("\"mode\":\"live\",", "") + "}}").getBytes(StandardCharsets.UTF_8));
        assertThrows(PolicyException.class, () -> build(review, REQUEST, REPOS, WORKERS, "acme/reviews", null));
        assertThrows(PolicyException.class, () -> build(review, REQUEST, REPOS, WORKERS, "acme/reviews", false));
        assertThrows(PolicyException.class, () -> build(review, REQUEST, REPOS, WORKERS, "evil/reviews", true));
        assertThrows(PolicyException.class, () -> build(review, REQUEST, REPOS, WORKERS, "bad", true));
        assertEquals("acme/reviews",
                build(review, REQUEST, REPOS, WORKERS, "acme/reviews", true).get("safe_output_repo").asText());
    }

    @Test
    void structuralEvidenceErrorsAreRejected() {
        ControlPolicy p = policy("");
        assertThrows(PolicyException.class, () -> build(p, REQUEST, REPOS, List.of(), CONTROL, null));
        assertThrows(PolicyException.class, () -> build(p, REQUEST, REPOS,
                List.of(WORKERS.get(0), WORKERS.get(0)), CONTROL, null));
        assertThrows(PolicyException.class, () -> OrchestratorRecord.build(p, REQUEST, REPOS, WORKERS, 0, CONTROL,
                null, SHA, CLOCK));
        assertThrows(PolicyException.class, () -> OrchestratorRecord.build(p, REQUEST, REPOS, WORKERS, 10, CONTROL,
                null, "abc", CLOCK));
    }
}
