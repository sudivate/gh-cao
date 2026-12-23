package org.cao.backend.policy;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ArrayNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.time.Clock;
import java.time.Instant;
import java.time.temporal.ChronoUnit;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Optional;
import java.util.regex.Pattern;

/**
 * Standalone precompute (specs/control-architecture.md CAO-EXE-005, §6.3). Admits a deterministic,
 * capped subset of verified inventory evidence and builds the single effective record. It performs no
 * discovery, dispatch or credential use: all repository facts arrive as {@link InventoryEvidence} and
 * {@link RepositoryVisibility}. Expected denials return a denial record; integrity failures throw.
 */
public final class StandaloneAdmission {
    private static final Pattern SHA = Pattern.compile("^[0-9a-f]{40}$");
    private static final ObjectMapper MAPPER = new ObjectMapper();

    private StandaloneAdmission() { }

    /**
     * @param reviewRepository admitted review destination for review-mode targets
     * @param dispatcherEnvelopePresent true if any dispatcher correlation input was supplied (forbidden)
     */
    public static ObjectNode precompute(ControlPolicy policy, StandaloneResolution resolution,
            InventoryEvidence evidence, String reviewRepository, RepositoryVisibility visibility,
            boolean dispatcherEnvelopePresent, String workflowSha, Clock clock) {
        if (workflowSha == null || !SHA.matcher(workflowSha).matches()) {
            throw new PolicyException("workflow SHA must be a 40-character lowercase hex commit");
        }
        if (dispatcherEnvelopePresent) {
            throw new PolicyException("standalone workflows must not carry a dispatcher envelope");
        }
        if (!resolution.authorized()) {
            return denial(resolution, workflowSha, clock);
        }
        PolicyResolver.requireRepository(reviewRepository, "safe_output_repo");
        ControlPolicy.Inventory inventory = resolution.inventory();
        List<RepositoryInfo> repositories = validatedEvidence(resolution, evidence, inventory);

        InventoryPartition.Result partition = InventoryPartition.select(
                repositories, inventory, resolution.targetRepository() != null);
        List<RepositoryInfo> active = partition.candidates().stream()
                .filter(repository -> !repository.archived() && !repository.disabled())
                .toList();
        int percentCap = active.isEmpty() ? 0
                : Math.max(1, (int) Math.ceil(active.size() * (double) resolution.rolloutPercent() / 100));
        int maximum = Math.min(resolution.maxRepositories(), percentCap);

        Map<String, Boolean> privateReview = new HashMap<>();
        ArrayNode admitted = MAPPER.createArrayNode();
        for (RepositoryInfo repository : active.subList(0, maximum)) {
            PolicyResolver.validateScope(resolution.scope(), resolution.controlRepository(), repository.fullName());
            Mode mode = resolution.targetModes().getOrDefault(
                    repository.fullName().toLowerCase(Locale.ROOT), resolution.mode());
            String destination = mode == Mode.LIVE ? repository.fullName() : reviewRepository;
            validateDestination(mode, destination, repository.fullName(), resolution.controlRepository(),
                    visibility, privateReview);
            ObjectNode candidate = admitted.addObject();
            candidate.put("id", repository.id());
            candidate.put("full_name", repository.fullName());
            candidate.put("archived", repository.archived());
            candidate.put("disabled", repository.disabled());
            candidate.put("private", repository.isPrivate());
            candidate.put("pushed_at", repository.pushedAt());
            candidate.put("default_branch", repository.defaultBranch());
            candidate.put("safe_output_mode", mode.wire());
            candidate.put("safe_output_repo", destination);
        }

        ObjectNode node = base(resolution, workflowSha, clock);
        node.put("authorized", true);
        node.put("reason", "authorized");
        node.put("target_repo", resolution.targetRepository() == null ? "" : resolution.targetRepository());
        node.put("safe_output_mode", resolution.mode().wire());
        node.put("safe_output_repo",
                resolution.mode() == Mode.LIVE && resolution.targetRepository() != null
                        ? resolution.targetRepository() : reviewRepository);
        node.put("max_repos", resolution.maxRepositories());
        node.put("rollout_percent", resolution.rolloutPercent());
        node.put("effective_max_repos", maximum);
        node.put("repo_source", evidence.source());
        node.put("inventory_version", partition.version());
        node.put("inventory_repository_count", partition.inventoryRepositoryCount());
        node.put("cell_count", inventory.cellCount());
        node.put("cell_index", inventory.cellIndex());
        node.put("cell_repository_count", partition.cellRepositoryCount());
        node.put("batch_size", inventory.batchSize());
        node.put("batch_index", inventory.batchIndex());
        node.put("batch_count", partition.batchCount());
        node.put("batch_id", partition.batchId());
        node.set("candidate_repositories", admitted);
        node.putArray("worker_workflows");
        return node;
    }

    private static List<RepositoryInfo> validatedEvidence(StandaloneResolution resolution,
            InventoryEvidence evidence, ControlPolicy.Inventory inventory) {
        if (evidence == null || !evidence.error().isEmpty()) {
            throw new PolicyException("standalone inventory unavailable");
        }
        List<String> allowed = resolution.scope().repositories();
        if (allowed.size() > inventory.maxScanRepositories()) {
            throw new PolicyException("allowed repos exceed max_scan_repos");
        }
        List<RepositoryInfo> repositories = evidence.repositories();
        if (resolution.targetRepository() != null) {
            if (!"target_repo".equals(evidence.source()) || repositories.size() != 1
                    || !repositories.get(0).fullName().equalsIgnoreCase(resolution.targetRepository())) {
                throw new PolicyException("inventory evidence must be the single requested target");
            }
        } else if (!allowed.isEmpty()) {
            List<String> seen = new ArrayList<>();
            repositories.forEach(repository -> seen.add(repository.fullName().toLowerCase(Locale.ROOT)));
            boolean exact = "allowed_repos".equals(evidence.source()) && seen.size() == allowed.size()
                    && allowed.stream().allMatch(name -> seen.contains(name.toLowerCase(Locale.ROOT)));
            if (!exact) {
                throw new PolicyException("inventory evidence must be exactly the enrolled allowed repositories");
            }
        } else if (!"organization".equals(evidence.source())) {
            throw new PolicyException("inventory evidence source is not permitted for an unrestricted scope");
        } else if (repositories.size() > inventory.maxScanRepositories()) {
            throw new PolicyException("inventory exceeds max_scan_repos; truncated evidence is not accepted");
        }
        return repositories;
    }

    /** Mirrors the destination rules of {@code validateOutputDestination} for non-debug standalone targets. */
    private static void validateDestination(Mode mode, String destination, String target, String control,
            RepositoryVisibility visibility, Map<String, Boolean> cache) {
        if (mode == Mode.LIVE) {
            if (!destination.equalsIgnoreCase(target)) {
                throw new PolicyException("live standalone safe_output_repo must equal target_repo");
            }
            return;
        }
        if (destination.equalsIgnoreCase(target) && !destination.equalsIgnoreCase(control)) {
            throw new PolicyException("review safe_output_repo must differ from target_repo");
        }
        if (destination.equalsIgnoreCase(control)) {
            return;
        }
        boolean isPrivate = cache.computeIfAbsent(destination.toLowerCase(Locale.ROOT), key -> {
            Optional<Boolean> found = visibility == null ? Optional.empty() : visibility.isPrivate(destination);
            return found.orElseThrow(() -> new PolicyException("review safe_output_repo must be accessible"));
        });
        if (!isPrivate) {
            throw new PolicyException("non-central review safe_output_repo must be private");
        }
    }

    private static ObjectNode denial(StandaloneResolution resolution, String workflowSha, Clock clock) {
        ObjectNode node = base(resolution, workflowSha, clock);
        node.put("authorized", false);
        node.put("reason", resolution.reason());
        node.put("safe_output_mode", Mode.REVIEW.wire());
        node.put("safe_output_repo", "");
        node.put("effective_max_repos", 0);
        node.putArray("candidate_repositories");
        node.putArray("worker_workflows");
        return node;
    }

    private static ObjectNode base(StandaloneResolution resolution, String workflowSha, Clock clock) {
        ObjectNode node = MAPPER.createObjectNode();
        node.put("schema_version", EffectiveRecord.SCHEMA_VERSION);
        node.put("control_role", "standalone");
        node.put("workflow", resolution.workflow());
        node.put("campaign", "");
        node.put("worker", "");
        node.put("control_repository", resolution.controlRepository());
        node.put("workflow_sha", workflowSha);
        node.put("policy_sha256", resolution.policyDigest());
        node.put("resolved_at", Instant.now(clock).truncatedTo(ChronoUnit.SECONDS).toString());
        return node;
    }
}
