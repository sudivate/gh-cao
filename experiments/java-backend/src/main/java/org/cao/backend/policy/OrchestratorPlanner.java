package org.cao.backend.policy;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ArrayNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.time.Clock;
import java.util.ArrayList;
import java.util.HashSet;
import java.util.List;
import java.util.Locale;
import java.util.Optional;
import java.util.Set;
import java.util.regex.Pattern;
import org.cao.backend.inventory.InventoryPartition;
import org.cao.backend.inventory.InventoryUnavailableException;
import org.cao.backend.inventory.RepositoryInventorySource;
import org.cao.backend.inventory.RepositoryMetadata;
import org.cao.backend.inventory.WorkflowCatalog;
import org.cao.backend.inventory.WorkflowEvidence;

/**
 * Orchestrator precompute (specs/control-architecture.md §4.4 CAO-EXE-001, §5.3 inventory, §6.2, §6.3,
 * T-RES-007): resolves policy, reads bounded repository evidence through {@link RepositoryInventorySource},
 * partitions it deterministically and writes the effective record. It performs no dispatch, mutation or
 * credential handling. Missing, partial or malformed evidence throws; it is never converted into a record.
 */
public final class OrchestratorPlanner {
    private static final String POLICY_PATH = ".github/workflows/cao.json";
    private static final Pattern SLUG = Pattern.compile("^[a-z0-9]+(?:-[a-z0-9]+)*$");
    private static final ObjectMapper MAPPER = new ObjectMapper();

    private final RepositoryInventorySource repositories;
    private final WorkflowCatalog workflows;
    private final Clock clock;

    public OrchestratorPlanner(RepositoryInventorySource repositories, WorkflowCatalog workflows, Clock clock) {
        this.repositories = repositories;
        this.workflows = workflows;
        this.clock = clock;
    }

    /**
     * @param request orchestrator request (static identity plus narrowing-only inputs)
     * @param configuredWorkers worker workflow slugs declared by the compiled workflow source, never by input
     * @param dispatchMax the compiled per-run dispatch ceiling, 1..1000
     * @param safeOutputRepository the review destination, owner/repository form
     * @param workflowSha exact workflow commit whose policy was parsed
     */
    public ObjectNode plan(ControlPolicy policy, ResolutionRequest request, List<String> configuredWorkers,
            int dispatchMax, String safeOutputRepository, String workflowSha) {
        if (policy == null || request == null || request.role() != Role.ORCHESTRATOR) {
            throw new PolicyException("an orchestrator request and policy are required");
        }
        EffectiveRecord.requireSha(workflowSha);
        Resolution resolution = PolicyResolver.resolve(policy, request);
        if (!resolution.authorized()) {
            return EffectiveRecord.build(policy, resolution, null, workflowSha, clock);
        }
        if (dispatchMax < 1 || dispatchMax > 1000) {
            throw new PolicyException("dispatch_max must be an integer from 1 through 1000");
        }
        List<String> declared = declaredWorkers(configuredWorkers);
        ControlPolicy.Campaign campaign = policy.campaigns().get(request.campaign());
        ControlPolicy.Inventory limits = policy.inventory();

        Source source = readInventory(policy, request.controlRepository(), limits.maxScanRepositories());
        List<RepositoryMetadata> scoped = new ArrayList<>();
        for (RepositoryMetadata repository : source.repositories()) {
            if (PolicyResolver.inScope(policy.scope(), request.controlRepository(), repository.fullName())) {
                scoped.add(repository);
            }
        }
        InventoryPartition.Selection selection;
        try {
            selection = InventoryPartition.select(scoped, limits.cellCount(), limits.cellIndex(),
                    limits.batchSize(), limits.batchIndex());
        } catch (IllegalArgumentException e) {
            throw new PolicyException(e.getMessage());
        }

        boolean modeNarrowed = request.safeOutputMode() != null && !request.safeOutputMode().isEmpty();
        ArrayNode candidates = MAPPER.createArrayNode();
        boolean reviewRouted = resolution.mode() == Mode.REVIEW;
        for (RepositoryMetadata repository : selection.candidates()) {
            Mode mode = candidateMode(campaign, repository, resolution.mode(), modeNarrowed);
            reviewRouted |= mode == Mode.REVIEW;
            candidates.add(candidate(repository, mode));
        }
        validateDestination(policy, request.controlRepository(), safeOutputRepository, reviewRouted);

        ArrayNode workerNodes = MAPPER.createArrayNode();
        int eligible = 0;
        List<WorkflowEvidence> installed = workflows.list(request.controlRepository());
        for (String slug : declared) {
            ObjectNode node = worker(slug, campaign, installed);
            if (node.get("eligible").asBoolean()) {
                eligible++;
            }
            workerNodes.add(node);
        }

        int candidateCount = selection.candidates().size();
        int percentCap = candidateCount == 0 ? 0
                : (int) Math.max(1, (candidateCount * (long) resolution.rolloutPercent() + 99) / 100);
        int workersPerTarget = Math.min(eligible, dispatchMax);
        int dispatchCap = workersPerTarget == 0 ? 0 : dispatchMax / workersPerTarget;
        int effective = Math.min(resolution.maxRepositories(), Math.min(percentCap, dispatchCap));

        ObjectNode node = MAPPER.createObjectNode();
        EffectiveRecord.common(node, resolution, "orchestrator", workflowSha, clock);
        node.put("worker", "");
        node.put("target_repo", "");
        node.put("safe_output_repo", safeOutputRepository);
        node.put("max_repos", resolution.maxRepositories());
        node.put("max_scan_repos", limits.maxScanRepositories());
        node.put("dispatch_max", dispatchMax);
        node.put("rollout_percent", resolution.rolloutPercent());
        node.put("effective_max_repos", effective);
        node.put("repo_source", source.name());
        node.put("repo_error", "");
        node.put("inventory_version", selection.inventoryVersion());
        node.put("inventory_repository_count", selection.inventoryRepositoryCount());
        node.put("total_repositories_scanned", selection.inventoryRepositoryCount());
        node.put("cell_count", selection.cellCount());
        node.put("cell_index", selection.cellIndex());
        node.put("cell_repository_count", selection.cellRepositoryCount());
        node.put("batch_size", selection.batchSize());
        node.put("batch_index", selection.batchIndex());
        node.put("batch_count", selection.batchCount());
        node.put("batch_id", selection.batchId());
        node.set("candidate_repositories", candidates);
        node.set("worker_workflows", workerNodes);
        ObjectNode sourceNode = node.putObject("policy_source");
        sourceNode.put("repository", request.controlRepository());
        sourceNode.put("path", POLICY_PATH);
        sourceNode.put("sha", workflowSha);
        return node;
    }

    private static List<String> declaredWorkers(List<String> configured) {
        if (configured == null || configured.isEmpty()) {
            throw new PolicyException("an orchestrator must declare at least one worker workflow in its compiled source");
        }
        Set<String> seen = new HashSet<>();
        for (String slug : configured) {
            if (slug == null || !SLUG.matcher(slug).matches() || !seen.add(slug)) {
                throw new PolicyException("declared worker workflows must be unique kebab-case slugs");
            }
        }
        return List.copyOf(configured);
    }

    private record Source(String name, List<RepositoryMetadata> repositories) { }

    /** Exact-enrollment repositories when allowed-repositories is set; otherwise one complete owner listing. */
    private Source readInventory(ControlPolicy policy, String controlRepository, int maxScan) {
        List<String> allowed = policy.scope().repositories();
        if (!allowed.isEmpty()) {
            if (allowed.size() > maxScan) {
                throw new PolicyException("allowed repositories exceed max-scan-repositories");
            }
            List<RepositoryMetadata> found = new ArrayList<>();
            for (String name : allowed) {
                RepositoryMetadata metadata = repositories.get(name).orElseThrow(() ->
                        new InventoryUnavailableException("inventory-unavailable",
                                "an allowed repository could not be read"));
                if (!metadata.fullName().equalsIgnoreCase(name)) {
                    throw new InventoryUnavailableException("inventory-response-invalid",
                            "repository metadata does not match the enrolled repository identity");
                }
                found.add(metadata);
            }
            return new Source("allowed_repos", found);
        }
        String owner = controlRepository.substring(0, controlRepository.indexOf('/'));
        RepositoryInventorySource.OwnerListing listing = repositories.listOwnerRepositories(owner, maxScan);
        if (listing.truncated() || listing.repositories().size() > maxScan) {
            throw new InventoryUnavailableException("inventory-unavailable",
                    "owner inventory exceeds max-scan-repositories; partial evidence is not accepted");
        }
        for (RepositoryMetadata repository : listing.repositories()) {
            if (!repository.owner().equalsIgnoreCase(owner)) {
                throw new InventoryUnavailableException("inventory-response-invalid",
                        "owner inventory returned a repository of another owner");
            }
        }
        return new Source("organization", listing.repositories());
    }

    /** A per-target mode applies as declared, except that a narrowing request also lowers it. */
    private static Mode candidateMode(ControlPolicy.Campaign campaign, RepositoryMetadata repository,
            Mode runMode, boolean modeNarrowed) {
        Mode declared = campaign.targets().get(repository.fullName().toLowerCase(Locale.ROOT));
        if (declared == null) {
            return runMode;
        }
        return modeNarrowed ? declared.lesser(runMode) : declared;
    }

    private static ObjectNode candidate(RepositoryMetadata repository, Mode mode) {
        ObjectNode node = MAPPER.createObjectNode();
        node.put("id", repository.id());
        node.put("full_name", repository.fullName());
        node.put("archived", repository.archived());
        node.put("disabled", repository.disabled());
        node.put("private", repository.isPrivate());
        node.put("pushed_at", repository.pushedAt());
        node.put("default_branch", repository.defaultBranch());
        node.put("safe_output_mode", mode.wire());
        return node;
    }

    /** Review output goes to the control repository or to an accessible, private, in-scope-owner repository. */
    private void validateDestination(ControlPolicy policy, String controlRepository, String destination,
            boolean reviewRouted) {
        PolicyResolver.requireRepositoryForm(destination, "safe_output_repo");
        PolicyResolver.requireOwnerInScope(policy.scope(), controlRepository, destination, "safe_output_repo");
        if (!reviewRouted || destination.equalsIgnoreCase(controlRepository)) {
            return;
        }
        Optional<RepositoryMetadata> found = repositories.get(destination);
        if (found.isEmpty() || !found.get().fullName().equalsIgnoreCase(destination)) {
            throw new PolicyException("review safe_output_repo must be accessible");
        }
        if (!found.get().isPrivate()) {
            throw new PolicyException("non-central review safe_output_repo must be private");
        }
    }

    private static ObjectNode worker(String slug, ControlPolicy.Campaign campaign, List<WorkflowEvidence> installed) {
        ControlPolicy.Worker policy = null;
        String workerName = null;
        for (var entry : campaign.workers().entrySet()) {
            if (entry.getValue().workflow().equals(slug)) {
                policy = entry.getValue();
                workerName = entry.getKey();
            }
        }
        String path = ".github/workflows/" + slug + ".lock.yml";
        WorkflowEvidence match = installed.stream().filter(item -> path.equals(item.path())).findFirst().orElse(null);
        boolean enabled = policy != null && policy.enabled();
        boolean eligible = enabled && match != null && match.active();
        String skip = policy == null ? "worker is not part of installed campaign"
                : !enabled ? "worker disabled by control-plane policy"
                : match == null ? "worker workflow unavailable"
                : !match.active() ? "worker workflow disabled" : null;
        ObjectNode node = MAPPER.createObjectNode();
        node.put("configured", slug);
        node.put("matched", match != null);
        node.put("worker", workerName);
        node.put("policy_enabled", enabled);
        node.put("max_mode", policy == null || policy.maxMode() == null ? null : policy.maxMode().wire());
        if (match == null) {
            node.putNull("id");
            node.putNull("name");
            node.putNull("path");
            node.put("state", "");
        } else {
            node.put("id", match.id());
            node.put("name", match.name());
            node.put("path", match.path());
            node.put("state", match.state() == null ? "" : match.state());
        }
        node.put("eligible", eligible);
        node.put("skip_reason", skip);
        return node;
    }
}
