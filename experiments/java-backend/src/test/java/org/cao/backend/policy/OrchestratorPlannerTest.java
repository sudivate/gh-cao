package org.cao.backend.policy;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.time.Clock;
import java.time.Instant;
import java.time.ZoneOffset;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.Optional;
import java.util.concurrent.atomic.AtomicInteger;
import java.util.stream.Stream;
import org.cao.backend.inventory.InventoryUnavailableException;
import org.cao.backend.inventory.RepositoryInventorySource;
import org.cao.backend.inventory.RepositoryMetadata;
import org.cao.backend.inventory.WorkflowCatalog;
import org.cao.backend.inventory.WorkflowEvidence;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.MethodSource;

/** Orchestrator effective records (T-RES-007), compared with the shared JavaScript resolver's output. */
class OrchestratorPlannerTest {
    private static final ObjectMapper MAPPER = new ObjectMapper();
    private static final Clock CLOCK = Clock.fixed(Instant.parse("2026-01-02T03:04:05Z"), ZoneOffset.UTC);
    private static final String CONTROL = "acme/control";
    private static final String SHA = "1".repeat(40);
    private static final JsonNode GOLDEN = load();

    private static JsonNode load() {
        try (InputStream in = OrchestratorPlannerTest.class
                .getResourceAsStream("/org/cao/backend/inventory/golden-orchestrator.json")) {
            return MAPPER.readTree(in);
        } catch (IOException e) {
            throw new IllegalStateException(e);
        }
    }

    static Stream<JsonNode> goldenCases() {
        List<JsonNode> cases = new ArrayList<>();
        GOLDEN.get("cases").forEach(cases::add);
        return cases.stream();
    }

    private static RepositoryMetadata metadata(JsonNode node) {
        return new RepositoryMetadata(node.get("id").asLong(), node.get("full_name").asText(),
                node.get("archived").asBoolean(), node.get("disabled").asBoolean(), node.get("private").asBoolean(),
                node.get("pushed_at").isNull() ? null : node.get("pushed_at").asText(),
                node.get("default_branch").isNull() ? null : node.get("default_branch").asText());
    }

    private static List<RepositoryMetadata> goldenInventory() {
        List<RepositoryMetadata> all = new ArrayList<>();
        GOLDEN.get("inventory").forEach(node -> all.add(metadata(node)));
        return all;
    }

    private static List<String> goldenWorkers() {
        List<String> workers = new ArrayList<>();
        GOLDEN.get("configuredWorkers").forEach(node -> workers.add(node.asText()));
        return workers;
    }

    private static WorkflowCatalog goldenCatalog() {
        List<WorkflowEvidence> items = new ArrayList<>();
        GOLDEN.get("workflows").forEach(node -> items.add(new WorkflowEvidence(node.get("id").asLong(),
                node.get("name").asText(), node.get("path").asText(), node.get("state").asText())));
        return repository -> items;
    }

    /** Synthetic in-memory evidence source that records every read. */
    private static final class FakeSource implements RepositoryInventorySource {
        private final List<RepositoryMetadata> repositories;
        private final boolean truncated;
        private final AtomicInteger reads = new AtomicInteger();

        FakeSource(List<RepositoryMetadata> repositories, boolean truncated) {
            this.repositories = repositories;
            this.truncated = truncated;
        }

        @Override
        public Optional<RepositoryMetadata> get(String fullName) {
            reads.incrementAndGet();
            return repositories.stream().filter(item -> item.fullName().equalsIgnoreCase(fullName)).findFirst();
        }

        @Override
        public OwnerListing listOwnerRepositories(String owner, int limit) {
            reads.incrementAndGet();
            List<RepositoryMetadata> owned = repositories.stream()
                    .filter(item -> item.owner().equalsIgnoreCase(owner)).limit(limit).toList();
            return new OwnerListing(owned, truncated);
        }
    }

    /** Re-parses so numeric node types (int versus long) do not affect equality. */
    private static JsonNode normalize(JsonNode node) {
        try {
            return MAPPER.readTree(node.toString());
        } catch (IOException e) {
            throw new IllegalStateException(e);
        }
    }

    private static ControlPolicy policy(String json) {
        return PolicyParser.parse(json.getBytes(StandardCharsets.UTF_8));
    }

    private static ResolutionRequest request(JsonNode request) {
        return new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dependabot", null, null,
                request.has("mode") ? request.get("mode").asText() : null,
                request.has("maxRepositories") ? request.get("maxRepositories").asInt() : null,
                request.has("rolloutPercent") ? request.get("rolloutPercent").asInt() : null);
    }

    private static OrchestratorPlanner planner(RepositoryInventorySource source, WorkflowCatalog catalog) {
        return new OrchestratorPlanner(source, catalog, CLOCK);
    }

    private static final String MINIMAL = """
            {"version":1,"control-plane":{"scope":{"allowed-owners":["acme"]},"inventory":{"max-scan-repositories":50},
            "campaigns":{"dependabot":{"mode":"review","max-repositories":5,
            "workers":{"update-planner":{"workflow":"dependabot-update-planner"}}}}}}
            """;
    private static final List<String> WORKERS = List.of("dependabot-update-planner");
    private static final ResolutionRequest PLAIN =
            new ResolutionRequest(Role.ORCHESTRATOR, CONTROL, "dependabot", null, null, null, null, null);

    private static WorkflowCatalog installed(String state) {
        return repository -> List.of(new WorkflowEvidence(7, "Planner",
                ".github/workflows/dependabot-update-planner.lock.yml", state));
    }

    @ParameterizedTest(name = "{0}")
    @MethodSource("goldenCases")
    void matchesSharedResolverFields(JsonNode golden) {
        ControlPolicy parsed = PolicyParser.parse(golden.get("policy").toString().getBytes(StandardCharsets.UTF_8));
        ObjectNode actual = planner(new FakeSource(goldenInventory(), false), goldenCatalog()).plan(parsed,
                request(golden.get("request")), goldenWorkers(), golden.get("dispatchMax").asInt(),
                golden.get("safeOutputRepository").asText(), golden.get("workflowSha").asText());
        JsonNode expected = golden.get("expected");
        for (String field : List.of("authorized", "reason", "control_role", "campaign", "worker", "target_repo",
                "safe_output_mode", "safe_output_repo", "max_repos", "max_scan_repos", "dispatch_max",
                "rollout_percent", "effective_max_repos", "repo_source", "repo_error", "inventory_version",
                "inventory_repository_count", "total_repositories_scanned", "cell_count", "cell_index",
                "cell_repository_count", "batch_size", "batch_index", "batch_count", "batch_id",
                "candidate_repositories", "worker_workflows", "policy_source")) {
            assertEquals(expected.get(field), normalize(actual.get(field)), field);
        }
        assertEquals(parsed.digest(), actual.get("policy_sha256").asText());
        assertEquals(SHA, actual.get("workflow_sha").asText());
        assertEquals(CONTROL, actual.get("control_repository").asText());
        assertEquals("2026-01-02T03:04:05Z", actual.get("resolved_at").asText());
        assertEquals(1, actual.get("schema_version").asInt());
    }

    @Test
    void deniedCampaignReadsNoEvidenceAndHasNoCandidates() {
        FakeSource source = new FakeSource(goldenInventory(), false);
        ControlPolicy denied = policy("{\"version\":1,\"control-plane\":{\"campaigns\":{\"dependabot\":{\"enabled\":false}}}}");
        ObjectNode record = planner(source, installed("active")).plan(denied, PLAIN, WORKERS, 1, CONTROL, SHA);
        assertFalse(record.get("authorized").asBoolean());
        assertEquals("campaign-disabled", record.get("reason").asText());
        assertEquals("orchestrator", record.get("control_role").asText());
        assertEquals(0, record.get("candidate_repositories").size());
        assertEquals(0, record.get("worker_workflows").size());
        assertEquals(0, record.get("effective_max_repos").asInt());
        assertEquals(0, source.reads.get());
    }

    @Test
    void widenedRequestsAndBadDispatchLimitsFailClosed() {
        ControlPolicy p = policy(MINIMAL);
        FakeSource source = new FakeSource(goldenInventory(), false);
        OrchestratorPlanner planner = planner(source, installed("active"));
        assertThrows(PolicyException.class, () -> planner.plan(p, new ResolutionRequest(Role.ORCHESTRATOR, CONTROL,
                "dependabot", null, null, "live", null, null), WORKERS, 1, CONTROL, SHA));
        assertThrows(PolicyException.class, () -> planner.plan(p, new ResolutionRequest(Role.ORCHESTRATOR, CONTROL,
                "dependabot", null, null, null, 6, null), WORKERS, 1, CONTROL, SHA));
        assertThrows(PolicyException.class, () -> planner.plan(p, PLAIN, WORKERS, 0, CONTROL, SHA));
        assertThrows(PolicyException.class, () -> planner.plan(p, PLAIN, WORKERS, 1001, CONTROL, SHA));
        assertThrows(PolicyException.class, () -> planner.plan(p, PLAIN, List.of(), 1, CONTROL, SHA));
        assertThrows(PolicyException.class, () -> planner.plan(p, PLAIN, List.of("Bad Slug"), 1, CONTROL, SHA));
        assertThrows(PolicyException.class, () -> planner.plan(p, PLAIN, List.of("a", "a"), 1, CONTROL, SHA));
        assertThrows(PolicyException.class, () -> planner.plan(p, PLAIN, WORKERS, 1, CONTROL, "abc"));
        assertThrows(PolicyException.class, () -> planner.plan(p, new ResolutionRequest(Role.WORKER, CONTROL,
                "dependabot", "update-planner", "acme/web", null, null, null), WORKERS, 1, CONTROL, SHA));
        assertEquals(0, source.reads.get());
    }

    @Test
    void incompleteInventoryEvidenceFailsClosed() {
        ControlPolicy owner = policy(MINIMAL);
        assertThrows(InventoryUnavailableException.class, () -> planner(new FakeSource(goldenInventory(), true),
                installed("active")).plan(owner, PLAIN, WORKERS, 1, CONTROL, SHA));
        ControlPolicy enrolled = policy("""
                {"version":1,"control-plane":{"scope":{"allowed-repositories":["acme/web","acme/missing"]},
                "campaigns":{"dependabot":{"workers":{"update-planner":{"workflow":"dependabot-update-planner"}}}}}}
                """);
        InventoryUnavailableException missing = assertThrows(InventoryUnavailableException.class,
                () -> planner(new FakeSource(goldenInventory(), false), installed("active"))
                        .plan(enrolled, PLAIN, WORKERS, 1, CONTROL, SHA));
        assertEquals("inventory-unavailable", missing.code());
        ControlPolicy tooMany = policy("""
                {"version":1,"control-plane":{"scope":{"allowed-repositories":["acme/web","acme/hundred"]},
                "inventory":{"max-scan-repositories":1},
                "campaigns":{"dependabot":{"workers":{"update-planner":{"workflow":"dependabot-update-planner"}}}}}}
                """);
        assertThrows(PolicyException.class, () -> planner(new FakeSource(goldenInventory(), false),
                installed("active")).plan(tooMany, PLAIN, WORKERS, 1, CONTROL, SHA));
    }

    @Test
    void redirectedMalformedAndForeignEvidenceIsRejected() {
        ControlPolicy enrolled = policy("""
                {"version":1,"control-plane":{"scope":{"allowed-repositories":["acme/web"]},
                "campaigns":{"dependabot":{"workers":{"update-planner":{"workflow":"dependabot-update-planner"}}}}}}
                """);
        RepositoryInventorySource redirected = new RepositoryInventorySource() {
            @Override
            public Optional<RepositoryMetadata> get(String fullName) {
                return Optional.of(new RepositoryMetadata(9, "acme/renamed", false, false, true, null, "main"));
            }

            @Override
            public OwnerListing listOwnerRepositories(String owner, int limit) {
                return new OwnerListing(List.of(), false);
            }
        };
        assertThrows(InventoryUnavailableException.class, () -> planner(redirected, installed("active"))
                .plan(enrolled, PLAIN, WORKERS, 1, CONTROL, SHA));
        RepositoryInventorySource foreign = new RepositoryInventorySource() {
            @Override
            public Optional<RepositoryMetadata> get(String fullName) {
                return Optional.empty();
            }

            @Override
            public OwnerListing listOwnerRepositories(String owner, int limit) {
                return new OwnerListing(List.of(new RepositoryMetadata(1, "other/repo", false, false, true, null, null)),
                        false);
            }
        };
        assertThrows(InventoryUnavailableException.class, () -> planner(foreign, installed("active"))
                .plan(policy(MINIMAL), PLAIN, WORKERS, 1, CONTROL, SHA));
        assertThrows(InventoryUnavailableException.class,
                () -> new RepositoryMetadata(0, "acme/x", false, false, true, null, null));
        assertThrows(InventoryUnavailableException.class,
                () -> new RepositoryMetadata(1, "no-slash", false, false, true, null, null));
        assertThrows(InventoryUnavailableException.class,
                () -> new RepositoryMetadata(1, "acme/x", false, false, true, "\ud800", null));
        List<RepositoryMetadata> twoIds = List.of(
                new RepositoryMetadata(1, "acme/dup", false, false, true, null, null),
                new RepositoryMetadata(2, "ACME/dup", false, false, true, null, null));
        assertThrows(InventoryUnavailableException.class, () -> planner(new FakeSource(twoIds, false),
                installed("active")).plan(policy(MINIMAL), PLAIN, WORKERS, 1, CONTROL, SHA));
    }

    @Test
    void outOfScopeOwnerRepositoriesAreNeverCandidates() {
        ControlPolicy otherOwnerOnly = policy("""
                {"version":1,"control-plane":{"scope":{"allowed-owners":["elsewhere"]},
                "campaigns":{"dependabot":{"workers":{"update-planner":{"workflow":"dependabot-update-planner"}}}}}}
                """);
        ObjectNode record = planner(new FakeSource(goldenInventory(), false), installed("active"))
                .plan(otherOwnerOnly, new ResolutionRequest(Role.ORCHESTRATOR, "elsewhere/control", "dependabot",
                        null, null, null, null, null), WORKERS, 1, "elsewhere/control", SHA);
        assertEquals(0, record.get("candidate_repositories").size());
        assertEquals(0, record.get("effective_max_repos").asInt());
    }

    @Test
    void reviewDestinationMustBeAccessiblePrivateAndInScope() {
        ControlPolicy p = policy(MINIMAL);
        List<RepositoryMetadata> repositories = new ArrayList<>(goldenInventory());
        repositories.add(new RepositoryMetadata(300, "acme/review-private", false, false, true, null, "main"));
        repositories.add(new RepositoryMetadata(301, "acme/review-public", false, false, false, null, "main"));
        OrchestratorPlanner planner = planner(new FakeSource(repositories, false), installed("active"));
        assertEquals("acme/review-private",
                planner.plan(p, PLAIN, WORKERS, 1, "acme/review-private", SHA).get("safe_output_repo").asText());
        assertThrows(PolicyException.class, () -> planner.plan(p, PLAIN, WORKERS, 1, "acme/review-public", SHA));
        assertThrows(PolicyException.class, () -> planner.plan(p, PLAIN, WORKERS, 1, "acme/review-absent", SHA));
        assertThrows(PolicyException.class, () -> planner.plan(p, PLAIN, WORKERS, 1, "outside/review", SHA));
        assertThrows(PolicyException.class, () -> planner.plan(p, PLAIN, WORKERS, 1, "not a repo", SHA));
    }

    @Test
    void workerEligibilityReflectsPolicyAndInstalledState() {
        List<RepositoryMetadata> one = List.of(new RepositoryMetadata(1, "acme/web", false, false, true, null, null));
        ControlPolicy p = policy(MINIMAL);
        ObjectNode active = planner(new FakeSource(one, false), installed("active")).plan(p, PLAIN, WORKERS, 4, CONTROL, SHA);
        assertTrue(active.get("worker_workflows").get(0).get("eligible").asBoolean());
        assertEquals(1, active.get("effective_max_repos").asInt());
        ObjectNode disabled = planner(new FakeSource(one, false), installed("disabled_manually"))
                .plan(p, PLAIN, WORKERS, 4, CONTROL, SHA);
        assertEquals("worker workflow disabled", disabled.get("worker_workflows").get(0).get("skip_reason").asText());
        assertEquals(0, disabled.get("effective_max_repos").asInt());
        ObjectNode missing = planner(new FakeSource(one, false), repository -> List.of())
                .plan(p, PLAIN, WORKERS, 4, CONTROL, SHA);
        assertEquals("worker workflow unavailable", missing.get("worker_workflows").get(0).get("skip_reason").asText());
        ControlPolicy off = policy(MINIMAL.replace("\"workflow\":\"dependabot-update-planner\"",
                "\"workflow\":\"dependabot-update-planner\",\"enabled\":false"));
        ObjectNode policyOff = planner(new FakeSource(one, false), installed("active")).plan(off, PLAIN, WORKERS, 4, CONTROL, SHA);
        assertEquals("worker disabled by control-plane policy",
                policyOff.get("worker_workflows").get(0).get("skip_reason").asText());
        assertEquals(0, policyOff.get("effective_max_repos").asInt());
        ObjectNode unknown = planner(new FakeSource(one, false), installed("active"))
                .plan(p, PLAIN, List.of("dependabot-update-planner", "dependabot-undeclared"), 4, CONTROL, SHA);
        assertEquals("worker is not part of installed campaign",
                unknown.get("worker_workflows").get(1).get("skip_reason").asText());
    }

    @Test
    void batchIndexBeyondCellIsRejectedAndLowercaseTargetKeysApply() {
        ControlPolicy tooFar = policy(MINIMAL.replace("\"max-scan-repositories\":50",
                "\"max-scan-repositories\":50,\"batch-size\":100,\"batch-index\":1"));
        assertThrows(PolicyException.class, () -> planner(new FakeSource(goldenInventory(), false),
                installed("active")).plan(tooFar, PLAIN, WORKERS, 1, CONTROL, SHA));
        ControlPolicy mixedCase = policy("""
                {"version":1,"control-plane":{"scope":{"allowed-owners":["acme"]},
                "campaigns":{"dependabot":{"mode":"live","targets":{"Acme/Web":{"mode":"review"}},
                "workers":{"update-planner":{"workflow":"dependabot-update-planner"}}}}}}
                """);
        ObjectNode record = planner(new FakeSource(goldenInventory(), false), installed("active"))
                .plan(mixedCase, PLAIN, WORKERS, 1, CONTROL, SHA);
        for (JsonNode candidate : record.get("candidate_repositories")) {
            assertEquals(candidate.get("full_name").asText().toLowerCase(Locale.ROOT).equals("acme/web")
                    ? "review" : "live", candidate.get("safe_output_mode").asText());
        }
    }
}
