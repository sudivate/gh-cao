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
import java.util.Optional;
import org.junit.jupiter.api.Test;

class StandaloneAdmissionTest {
    private static final String CONTROL = "acme/control";
    private static final String REVIEW = "acme/review";
    private static final String REF = CONTROL + "/.github/workflows/audit.lock.yml@refs/heads/main";
    private static final String SHA = "a".repeat(40);
    private static final Clock CLOCK = Clock.fixed(Instant.parse("2026-01-01T00:00:00Z"), ZoneOffset.UTC);
    private static final RepositoryVisibility PRIVATE_REVIEW = repository -> Optional.of(true);

    private static ControlPolicy policy(String control) {
        return PolicyParser.parse(("{\"version\":1,\"control-plane\":" + control + "}")
                .getBytes(StandardCharsets.UTF_8));
    }

    private static RepositoryInfo repo(long id, String name, boolean archived, boolean disabled) {
        return new RepositoryInfo(id, name, archived, disabled, true, "2026-01-01T00:00:00Z", "main");
    }

    private static InventoryEvidence org(RepositoryInfo... repositories) {
        return new InventoryEvidence("organization", List.of(repositories), "");
    }

    private static JsonNode run(ControlPolicy policy, StandaloneRequest request, InventoryEvidence evidence) {
        return StandaloneAdmission.precompute(policy, StandaloneResolver.resolve(policy, request), evidence,
                REVIEW, PRIVATE_REVIEW, false, SHA, CLOCK);
    }

    private static StandaloneRequest audit() {
        return new StandaloneRequest(CONTROL, "audit", REF, null, null, null, null);
    }

    @Test
    void admitsADeterministicCappedSubsetExcludingArchivedAndDisabledRepositories() {
        ControlPolicy policy = policy("""
                {"workflows":{"audit":{"max-repositories":3,"rollout-percent":50}}}""");
        JsonNode record = run(policy, audit(), org(
                repo(4, "acme/d", false, false), repo(1, "acme/a", false, false),
                repo(2, "acme/b", true, false), repo(3, "acme/c", false, true),
                repo(6, "acme/f", false, false), repo(5, "acme/e", false, false)));
        assertTrue(record.get("authorized").asBoolean());
        assertEquals("standalone", record.get("control_role").asText());
        assertEquals("audit", record.get("workflow").asText());
        assertEquals("", record.get("campaign").asText());
        assertEquals("", record.get("worker").asText());
        assertEquals(0, record.get("worker_workflows").size());
        assertEquals(CONTROL, record.get("control_repository").asText());
        assertEquals(SHA, record.get("workflow_sha").asText());
        assertEquals("2026-01-01T00:00:00Z", record.get("resolved_at").asText());
        assertEquals(64 + "sha256:".length(), record.get("inventory_version").asText().length());
        assertEquals(6, record.get("inventory_repository_count").asInt());
        // 4 active repositories, 50% rounds up to 2, below the max-repositories cap of 3.
        assertEquals(2, record.get("effective_max_repos").asInt());
        JsonNode admitted = record.get("candidate_repositories");
        assertEquals(2, admitted.size());
        assertEquals("acme/a", admitted.get(0).get("full_name").asText());
        assertEquals("acme/d", admitted.get(1).get("full_name").asText());
        assertEquals("review", admitted.get(0).get("safe_output_mode").asText());
        assertEquals(REVIEW, admitted.get(0).get("safe_output_repo").asText());
        assertEquals(record, run(policy, audit(), org(
                repo(5, "acme/e", false, false), repo(6, "acme/f", false, false), repo(4, "acme/d", false, false),
                repo(3, "acme/c", false, true), repo(2, "acme/b", true, false), repo(1, "acme/a", false, false))));
    }

    @Test
    void liveTargetsRouteOnlyToThemselvesAndEveryTargetCarriesItsOwnMode() {
        ControlPolicy policy = policy("""
                {"scope":{"allowed-owners":["acme"]},
                 "workflows":{"audit":{"max-repositories":5,"targets":{"acme/a":{"mode":"live"}}}}}""");
        JsonNode admitted = run(policy, audit(), org(repo(1, "acme/a", false, false), repo(2, "acme/b", false, false)))
                .get("candidate_repositories");
        assertEquals("live", admitted.get(0).get("safe_output_mode").asText());
        assertEquals("acme/a", admitted.get(0).get("safe_output_repo").asText());
        assertEquals("review", admitted.get(1).get("safe_output_mode").asText());
        assertEquals(REVIEW, admitted.get(1).get("safe_output_repo").asText());
    }

    @Test
    void emptyAdmittedSetIsAuthorizedButCarriesNoTargets() {
        JsonNode record = run(policy("{\"workflows\":{\"audit\":{}}}"), audit(),
                org(repo(1, "acme/a", true, false)));
        assertTrue(record.get("authorized").asBoolean());
        assertEquals(0, record.get("effective_max_repos").asInt());
        assertEquals(0, record.get("candidate_repositories").size());
    }

    @Test
    void unavailableOrMismatchedInventoryEvidenceFailsClosed() {
        ControlPolicy open = policy("{\"workflows\":{\"audit\":{}}}");
        assertThrows(PolicyException.class, () -> run(open, audit(), InventoryEvidence.unavailable("organization", "x")));
        assertThrows(PolicyException.class, () -> run(open, audit(), null));
        assertThrows(PolicyException.class,
                () -> run(open, audit(), new InventoryEvidence("allowed_repos", List.of(), "")));
        ControlPolicy enrolled = policy("""
                {"scope":{"allowed-repositories":["acme/a","acme/b"]},"workflows":{"audit":{}}}""");
        assertThrows(PolicyException.class, () -> run(enrolled, audit(), new InventoryEvidence(
                "allowed_repos", List.of(repo(1, "acme/a", false, false)), "")));
        assertThrows(PolicyException.class, () -> run(enrolled, audit(), new InventoryEvidence(
                "allowed_repos", List.of(repo(1, "acme/a", false, false), repo(3, "acme/c", false, false)), "")));
        assertEquals(2, run(enrolled, audit(), new InventoryEvidence("allowed_repos",
                List.of(repo(2, "acme/b", false, false), repo(1, "acme/a", false, false)), ""))
                .get("inventory_repository_count").asInt());
        ControlPolicy bounded = policy("{\"inventory\":{\"max-scan-repositories\":1},\"workflows\":{\"audit\":{}}}");
        assertThrows(PolicyException.class, () -> run(bounded, audit(),
                org(repo(1, "acme/a", false, false), repo(2, "acme/b", false, false))));
    }

    @Test
    void outOfScopeInventoryRepositoriesAreNotAdmitted() {
        ControlPolicy policy = policy("{\"workflows\":{\"audit\":{\"max-repositories\":5}}}");
        assertThrows(PolicyException.class, () -> run(policy, audit(), org(repo(1, "evil/a", false, false))));
    }

    @Test
    void reviewDestinationMustBePrivateAccessibleAndDistinctFromTheTarget() {
        ControlPolicy policy = policy("{\"workflows\":{\"audit\":{\"max-repositories\":5}}}");
        StandaloneResolution resolution = StandaloneResolver.resolve(policy, audit());
        InventoryEvidence evidence = org(repo(1, "acme/a", false, false));
        assertThrows(PolicyException.class, () -> StandaloneAdmission.precompute(policy, resolution, evidence,
                REVIEW, repository -> Optional.of(false), false, SHA, CLOCK));
        assertThrows(PolicyException.class, () -> StandaloneAdmission.precompute(policy, resolution, evidence,
                REVIEW, repository -> Optional.empty(), false, SHA, CLOCK));
        assertThrows(PolicyException.class, () -> StandaloneAdmission.precompute(policy, resolution, evidence,
                REVIEW, null, false, SHA, CLOCK));
        assertThrows(PolicyException.class, () -> StandaloneAdmission.precompute(policy, resolution, evidence,
                "acme/a", PRIVATE_REVIEW, false, SHA, CLOCK));
        assertTrue(StandaloneAdmission.precompute(policy, resolution, evidence, CONTROL,
                repository -> Optional.empty(), false, SHA, CLOCK).get("authorized").asBoolean());
    }

    @Test
    void dispatcherEnvelopeAndMalformedShaAreRejected() {
        ControlPolicy policy = policy("{\"workflows\":{\"audit\":{}}}");
        StandaloneResolution resolution = StandaloneResolver.resolve(policy, audit());
        InventoryEvidence evidence = org(repo(1, "acme/a", false, false));
        assertThrows(PolicyException.class, () -> StandaloneAdmission.precompute(
                policy, resolution, evidence, REVIEW, PRIVATE_REVIEW, true, SHA, CLOCK));
        assertThrows(PolicyException.class, () -> StandaloneAdmission.precompute(
                policy, resolution, evidence, REVIEW, PRIVATE_REVIEW, false, "ABC", CLOCK));
    }

    @Test
    void singleTargetUsesTargetEvidenceAndBypassesCells() {
        ControlPolicy policy = policy("""
                {"inventory":{"cell-count":2,"cell-index":1},"workflows":{"audit":{"targets":{"acme/a":{"mode":"live"}}}}}""");
        StandaloneRequest request = new StandaloneRequest(CONTROL, "audit", REF, "acme/a", null, null, null);
        JsonNode record = run(policy, request,
                new InventoryEvidence("target_repo", List.of(repo(2, "acme/a", false, false)), ""));
        assertEquals("acme/a", record.get("target_repo").asText());
        assertEquals("live", record.get("safe_output_mode").asText());
        assertEquals("acme/a", record.get("safe_output_repo").asText());
        assertEquals(1, record.get("candidate_repositories").size());
        assertThrows(PolicyException.class, () -> run(policy, request, org(repo(2, "acme/a", false, false))));
        assertThrows(PolicyException.class, () -> run(policy, request,
                new InventoryEvidence("target_repo", List.of(repo(2, "acme/z", false, false)), "")));
    }

    @Test
    void deniedResolutionYieldsADenialRecordWithNoCandidatesOrInventoryRead() {
        ControlPolicy policy = policy("{\"workflows\":{\"audit\":{\"enabled\":false}}}");
        JsonNode record = run(policy, audit(), null);
        assertFalse(record.get("authorized").asBoolean());
        assertEquals("workflow-disabled", record.get("reason").asText());
        assertEquals("review", record.get("safe_output_mode").asText());
        assertEquals("", record.get("safe_output_repo").asText());
        assertEquals(0, record.get("candidate_repositories").size());
        assertFalse(record.has("inventory_version"));
    }
}
