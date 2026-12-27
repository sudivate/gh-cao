package org.cao.backend.policy;

import com.fasterxml.jackson.databind.node.ArrayNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.time.Clock;
import java.util.List;
import java.util.Locale;
import java.util.regex.Pattern;

/**
 * Orchestrator precompute (specs/control-architecture.md §4.4 CAO-EXE-001, §6.2 steps 4-7, §6.3). It resolves
 * policy, then admits a bounded, deterministic candidate batch and the eligible workers from supplied evidence.
 * It reads nothing, dispatches nothing and holds no credential: authority only narrows, and any missing or
 * unavailable required evidence throws {@link PolicyException} instead of producing a success-shaped record.
 */
public final class OrchestratorPlanner {
    static final String POLICY_PATH = ".github/workflows/cao.json";
    private static final Pattern SLUG = Pattern.compile("^[a-z0-9]+(?:-[a-z0-9]+)*$");
    private static final Pattern REPOSITORY = Pattern.compile("^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$");

    private OrchestratorPlanner() { }

    public static ObjectNode plan(ControlPolicy policy, ResolutionRequest request, OrchestratorEvidence evidence,
            String workflowSha, Clock clock) {
        EffectiveRecord.requireSha(workflowSha);
        if (request == null || request.role() != Role.ORCHESTRATOR) {
            throw new PolicyException("orchestrator planning requires an orchestrator request");
        }
        Resolution resolution = PolicyResolver.resolve(policy, request);
        if (!resolution.authorized()) {
            return EffectiveRecord.build(policy, resolution, null, workflowSha, clock);
        }
        if (evidence == null || evidence.inventory() == null || evidence.workflows() == null) {
            throw new PolicyException("orchestrator planning requires inventory and workflow evidence");
        }
        if (evidence.dispatchMaximum() < 1 || evidence.dispatchMaximum() > 1000) {
            throw new PolicyException("dispatch_max must be an integer from 1 through 1000");
        }
        validateDestination(policy, resolution, evidence);
        if (evidence.configuredWorkers().isEmpty()) {
            throw new PolicyException("an orchestrator must declare at least one dispatchable worker workflow");
        }
        InventorySnapshot inventory = evidence.inventory();
        if (!inventory.error().isEmpty()) {
            throw new PolicyException("required repository inventory is unavailable");
        }
        ControlPolicy.Inventory limits = policy.inventory();
        if (!"allowed_repos".equals(inventory.source()) && !"organization".equals(inventory.source())) {
            throw new PolicyException("unsupported repository inventory source");
        }
        boolean truncated = inventory.repositories().size() > limits.maxScanRepositories();
        List<RepositoryInfo> scanned = scan(inventory, limits.maxScanRepositories());
        List<RepositoryInfo> inScope = scanned.stream()
                .filter(repository -> PolicyResolver.inScope(policy.scope(), request.controlRepository(),
                        repository.fullName()))
                .toList();
        InventoryPartition partition = InventoryPartition.of(inScope, limits);

        ControlPolicy.Campaign campaign = policy.campaigns().get(request.campaign());
        ObjectNode record = EffectiveRecord.common(resolution, workflowSha, clock);
        ArrayNode candidates = record.putArray("candidate_repositories");
        for (RepositoryInfo repository : partition.candidates()) {
            Mode mode = campaign.targets().get(repository.fullName().toLowerCase(Locale.ROOT));
            if (mode == null) {
                mode = resolution.mode();
            } else if (request.safeOutputMode() != null && !request.safeOutputMode().isEmpty()) {
                mode = mode.lesser(resolution.mode());
            }
            ObjectNode node = candidates.addObject();
            node.put("id", repository.id());
            node.put("full_name", repository.fullName());
            node.put("archived", repository.archived());
            node.put("disabled", repository.disabled());
            node.put("private", repository.isPrivate());
            node.put("pushed_at", repository.pushedAt());
            node.put("default_branch", repository.defaultBranch());
            node.put("safe_output_mode", mode.wire());
        }

        ArrayNode workers = record.putArray("worker_workflows");
        int eligible = 0;
        for (String configured : evidence.configuredWorkers()) {
            if (!SLUG.matcher(configured).matches()) {
                throw new PolicyException("configured worker workflow must be a lowercase kebab-case slug");
            }
            ObjectNode node = workers.addObject();
            if (describeWorker(node, configured, campaign, evidence.workflows())) {
                eligible++;
            }
        }
        int candidateCount = partition.candidates().size();
        int percentCap = candidateCount == 0 ? 0
                : Math.max(1, (int) (((long) candidateCount * resolution.rolloutPercent() + 99) / 100));
        int perTarget = Math.min(eligible, evidence.dispatchMaximum());
        int dispatchCap = perTarget == 0 ? 0 : evidence.dispatchMaximum() / perTarget;

        record.put("control_role", "orchestrator");
        record.put("worker", "");
        record.put("enabled", true);
        record.put("target_repo", "");
        record.put("organization", request.controlRepository().substring(0, request.controlRepository().indexOf('/')));
        record.put("max_repos", resolution.maxRepositories());
        record.put("max_scan_repos", limits.maxScanRepositories());
        record.put("dispatch_max", evidence.dispatchMaximum());
        record.put("rollout_percent", resolution.rolloutPercent());
        record.put("effective_max_repos", Math.min(resolution.maxRepositories(), Math.min(percentCap, dispatchCap)));
        record.put("safe_output_repo", evidence.safeOutputRepository());
        record.put("repo_source", inventory.source());
        record.put("repo_error", "");
        record.put("inventory_truncated", truncated);
        ObjectNode source = record.putObject("policy_source");
        source.put("repository", request.controlRepository());
        source.put("path", POLICY_PATH);
        source.put("sha", workflowSha);
        record.put("inventory_version", partition.version());
        record.put("inventory_repository_count", partition.inventoryRepositoryCount());
        record.put("cell_count", partition.cellCount());
        record.put("cell_index", partition.cellIndex());
        record.put("cell_repository_count", partition.cellRepositoryCount());
        record.put("batch_size", partition.batchSize());
        record.put("batch_index", partition.batchIndex());
        record.put("batch_count", partition.batchCount());
        record.put("batch_id", partition.batchId());
        record.put("total_repositories_scanned", partition.inventoryRepositoryCount());
        return record;
    }

    /** An exact enrolled list over the scan ceiling is rejected; an organization scan is bounded by it. */
    private static List<RepositoryInfo> scan(InventorySnapshot inventory, int maximum) {
        List<RepositoryInfo> repositories = inventory.repositories();
        if (repositories.size() <= maximum) {
            return repositories;
        }
        if ("allowed_repos".equals(inventory.source())) {
            throw new PolicyException("allowed repos exceed max-scan-repositories");
        }
        return repositories.subList(0, maximum);
    }

    /** Fills one worker entry and reports eligibility; skip reasons follow the reference precompute. */
    private static boolean describeWorker(ObjectNode node, String configured, ControlPolicy.Campaign campaign,
            List<WorkflowInfo> workflows) {
        String name = null;
        ControlPolicy.Worker policy = null;
        for (var entry : campaign.workers().entrySet()) {
            if (entry.getValue().workflow().equals(configured)) {
                name = entry.getKey();
                policy = entry.getValue();
            }
        }
        String path = ".github/workflows/" + configured + ".lock.yml";
        WorkflowInfo match = workflows.stream().filter(candidate -> path.equals(candidate.path())).findFirst()
                .orElse(null);
        boolean active = match != null && (match.state() == null || !match.state().startsWith("disabled"));
        boolean enabled = policy != null && policy.enabled();
        boolean eligible = enabled && active;
        String reason = policy == null ? "worker is not part of installed campaign"
                : !enabled ? "worker disabled by control-plane policy"
                : match == null ? "worker workflow unavailable"
                : !active ? "worker workflow disabled" : null;
        node.put("configured", configured);
        node.put("matched", match != null);
        node.put("worker", name);
        node.put("policy_enabled", enabled);
        node.put("max_mode", policy == null || policy.maxMode() == null ? null : policy.maxMode().wire());
        node.put("id", match == null ? null : Long.valueOf(match.id()));
        node.put("name", match == null ? null : match.name());
        node.put("path", match == null ? null : match.path());
        node.put("state", match == null || match.state() == null ? "" : match.state());
        node.put("eligible", eligible);
        node.put("skip_reason", reason);
        return eligible;
    }

    private static void validateDestination(ControlPolicy policy, Resolution resolution, OrchestratorEvidence evidence) {
        String destination = evidence.safeOutputRepository();
        if (destination == null || !REPOSITORY.matcher(destination).matches()) {
            throw new PolicyException("safe_output_repo must use owner/repository form");
        }
        String control = resolution.controlRepository();
        if (!PolicyResolver.ownerAllowed(policy.scope(), control, destination.toLowerCase(Locale.ROOT))) {
            throw new PolicyException("safe_output_repo owner is outside control-plane.scope.allowed-owners");
        }
        if (resolution.mode() == Mode.LIVE || destination.equalsIgnoreCase(control)) {
            return;
        }
        if (evidence.safeOutputRepositoryPrivate() == null) {
            throw new PolicyException("review safe_output_repo must be accessible");
        }
        if (!evidence.safeOutputRepositoryPrivate()) {
            throw new PolicyException("non-central review safe_output_repo must be private");
        }
    }
}
