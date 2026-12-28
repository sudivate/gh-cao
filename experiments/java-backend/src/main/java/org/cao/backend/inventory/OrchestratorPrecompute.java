package org.cao.backend.inventory;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ArrayNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.time.Clock;
import java.time.Instant;
import java.time.temporal.ChronoUnit;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.regex.Pattern;
import org.cao.backend.policy.ControlPolicy;
import org.cao.backend.policy.Mode;
import org.cao.backend.policy.PolicyException;
import org.cao.backend.policy.PolicyResolver;
import org.cao.backend.policy.Resolution;
import org.cao.backend.policy.ResolutionRequest;
import org.cao.backend.policy.Role;

/**
 * Orchestrator effective record (specs/control-architecture.md §6.2 steps 3-7, §6.3): resolves policy,
 * reads bounded inventory through {@link RepositoryInventory}, partitions it deterministically, applies
 * the repository/rollout/dispatch caps and records eligible worker workflows with skip reasons.
 *
 * <p>Field names follow the record written by the reference resolver so consumers can treat
 * {@code candidate_repositories}, {@code worker_workflows}, {@code effective_max_repos},
 * {@code safe_output_mode} and {@code safe_output_repo} as authoritative.
 */
public final class OrchestratorPrecompute {
    public static final String POLICY_PATH = ".github/workflows/cao.json";
    private static final Pattern SHA = Pattern.compile("^[0-9a-f]{40}$");
    private static final Pattern REPOSITORY = Pattern.compile("^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$");
    private static final ObjectMapper MAPPER = new ObjectMapper();

    /**
     * Run inputs that are not policy.
     *
     * @param configuredWorkflows static worker workflow slugs of the compiled orchestrator, in order
     * @param workflowStates installed worker workflow state by slug ({@code active}, {@code disabled_*});
     *     a slug missing from this map is reported unavailable
     * @param dispatchMaximum total dispatches the orchestrator may make, 1..1000
     * @param safeOutputRepository review destination
     */
    public record Inputs(
            String workflowSha,
            List<String> configuredWorkflows,
            Map<String, String> workflowStates,
            int dispatchMaximum,
            String safeOutputRepository) { }

    private OrchestratorPrecompute() { }

    /** Expected denial record: no inventory is read and no work may be dispatched (T-RES-006). */
    public static ObjectNode denied(Resolution resolution, String workflowSha) {
        requireSha(workflowSha);
        if (resolution.authorized() || resolution.role() != Role.ORCHESTRATOR) {
            throw new PolicyException("a denial record requires a denied orchestrator resolution");
        }
        ObjectNode node = MAPPER.createObjectNode();
        node.put("authorized", false);
        node.put("reason", resolution.reason());
        node.put("control_role", "orchestrator");
        node.put("campaign", resolution.campaign());
        node.put("worker", "");
        node.put("enabled", false);
        node.put("effective_max_repos", 0);
        node.put("repo_error", "");
        node.putArray("candidate_repositories");
        node.putArray("worker_workflows");
        policySource(node, resolution.controlRepository(), workflowSha);
        return node;
    }

    public static ObjectNode build(ControlPolicy policy, ResolutionRequest request, Inputs inputs,
            RepositoryInventory inventory, Clock clock) {
        if (policy == null || request == null || inputs == null || inventory == null) {
            throw new PolicyException("policy, request, inputs and inventory are required");
        }
        requireSha(inputs.workflowSha());
        if (request.role() != Role.ORCHESTRATOR) {
            throw new PolicyException("an orchestrator record requires the orchestrator role");
        }
        Resolution resolution = PolicyResolver.resolve(policy, request);
        if (!resolution.authorized()) {
            return denied(resolution, inputs.workflowSha());
        }
        if (inputs.dispatchMaximum() < 1 || inputs.dispatchMaximum() > 1000) {
            throw new PolicyException("dispatch_max must be an integer from 1 through 1000");
        }
        if (inputs.configuredWorkflows() == null || inputs.configuredWorkflows().isEmpty()) {
            throw new PolicyException("an orchestrator must declare at least one worker workflow");
        }
        String control = resolution.controlRepository();
        validateDestination(resolution.mode(), inputs.safeOutputRepository(), control);
        if (!ownerAllowed(policy.scope(), control, inputs.safeOutputRepository())) {
            throw new PolicyException("safe_output_repo owner is outside control-plane.scope.allowed-owners");
        }

        ControlPolicy.Inventory configuration = policy.inventory();
        String owner = control.substring(0, control.indexOf('/'));
        List<String> exact = policy.scope().repositories();
        RepositoryInventory.Result read = inventory.read(
                new RepositoryInventory.Query(owner, exact, configuration.maxScanRepositories()));
        if (read == null || read.repositories() == null || read.source() == null) {
            throw new InventoryUnavailableException("inventory result is incomplete", "inventory-unavailable");
        }
        if (read.truncated() || read.repositories().size() > configuration.maxScanRepositories()) {
            throw new InventoryUnavailableException(
                    "inventory exceeds max-scan-repositories; a partial inventory is never used", "inventory-truncated");
        }
        List<Repository> inScope = read.repositories().stream()
                .filter(repository -> inScope(policy.scope(), control, repository.fullName()))
                .toList();
        InventoryPartition.Selection selection = InventoryPartition.select(inScope, configuration);

        ControlPolicy.Campaign campaign = policy.campaigns().get(resolution.campaign());
        ArrayNode workers = MAPPER.createArrayNode();
        int eligibleWorkers = 0;
        for (String configured : inputs.configuredWorkflows()) {
            ObjectNode worker = worker(configured, campaign, inputs.workflowStates());
            if (worker.get("eligible").asBoolean()) {
                eligibleWorkers++;
            }
            workers.add(worker);
        }
        int candidateCount = selection.candidates().size();
        int percentCap = candidateCount == 0 ? 0
                : (int) Math.max(1, ((long) candidateCount * resolution.rolloutPercent() + 99) / 100);
        int workersPerTarget = Math.min(eligibleWorkers, inputs.dispatchMaximum());
        int dispatchCap = workersPerTarget == 0 ? 0 : inputs.dispatchMaximum() / workersPerTarget;
        int effective = Math.min(resolution.maxRepositories(), Math.min(percentCap, dispatchCap));

        Mode requested = request.safeOutputMode() == null || request.safeOutputMode().isEmpty() ? null
                : Mode.parse(request.safeOutputMode(), "safe_output_mode");
        ArrayNode candidates = MAPPER.createArrayNode();
        for (Repository repository : selection.candidates()) {
            Mode mode = campaign.targets().getOrDefault(repository.fullName().toLowerCase(Locale.ROOT),
                    resolution.mode());
            if (requested != null) {
                mode = mode.lesser(requested);
            }
            candidates.add(candidate(repository, mode));
        }

        ObjectNode node = MAPPER.createObjectNode();
        node.put("schema_version", 1);
        node.put("authorized", true);
        node.put("reason", "authorized");
        node.put("control_role", "orchestrator");
        node.put("campaign", resolution.campaign());
        node.put("bundle", resolution.campaign());
        node.put("worker", "");
        node.put("enabled", true);
        node.put("target_repo", "");
        node.put("organization", owner);
        node.put("control_repository", control);
        node.put("workflow_sha", inputs.workflowSha());
        node.put("policy_sha256", resolution.policyDigest());
        node.put("resolved_at", Instant.now(clock).truncatedTo(ChronoUnit.SECONDS).toString());
        node.put("max_repos", resolution.maxRepositories());
        node.put("max_scan_repos", configuration.maxScanRepositories());
        node.put("dispatch_max", inputs.dispatchMaximum());
        node.put("rollout_percent", resolution.rolloutPercent());
        node.put("effective_max_repos", effective);
        node.put("safe_output_mode", resolution.mode().wire());
        node.put("safe_output_repo", inputs.safeOutputRepository());
        node.put("repo_source", read.source());
        node.put("repo_error", "");
        node.put("inventory_status", "complete");
        node.put("inventory_version", selection.version());
        node.put("inventory_repository_count", selection.inventoryCount());
        node.put("total_repositories_scanned", selection.inventoryCount());
        node.put("cell_count", selection.cellCount());
        node.put("cell_index", selection.cellIndex());
        node.put("cell_repository_count", selection.cellRepositoryCount());
        node.put("batch_size", selection.batchSize());
        node.put("batch_index", selection.batchIndex());
        node.put("batch_count", selection.batchCount());
        node.put("batch_id", selection.batchId());
        policySource(node, control, inputs.workflowSha());
        node.set("candidate_repositories", candidates);
        node.set("worker_workflows", workers);
        return node;
    }

    /**
     * Review output is only supported to the control repository itself; routing review to another
     * repository requires verifying that it is private, which no adapter provides yet.
     */
    private static void validateDestination(Mode mode, String destination, String control) {
        if (destination == null || !REPOSITORY.matcher(destination).matches()) {
            throw new PolicyException("safe_output_repo must use owner/repository form");
        }
        if (mode == Mode.REVIEW && !destination.equalsIgnoreCase(control)) {
            throw new PolicyException(
                    "review safe_output_repo other than the control repository is not supported without private-repository verification");
        }
    }

    private static boolean ownerAllowed(ControlPolicy.Scope scope, String control, String repository) {
        String owner = repository.substring(0, repository.indexOf('/'));
        List<String> owners = scope.owners().isEmpty() ? List.of(control.substring(0, control.indexOf('/'))) : scope.owners();
        return owners.stream().anyMatch(candidate -> candidate.equalsIgnoreCase(owner));
    }

    /** Same owner/repository rules as {@link PolicyResolver#validateScope}, as a filter. */
    private static boolean inScope(ControlPolicy.Scope scope, String control, String repository) {
        return ownerAllowed(scope, control, repository)
                && (scope.repositories().isEmpty()
                        || scope.repositories().stream().anyMatch(candidate -> candidate.equalsIgnoreCase(repository)));
    }

    private static ObjectNode worker(String workflow, ControlPolicy.Campaign campaign, Map<String, String> states) {
        ControlPolicy.Worker policy = null;
        String name = null;
        for (Map.Entry<String, ControlPolicy.Worker> entry : campaign.workers().entrySet()) {
            if (entry.getValue().workflow().equals(workflow)) {
                policy = entry.getValue();
                name = entry.getKey();
            }
        }
        String state = states == null ? null : states.get(workflow);
        boolean enabled = policy != null && policy.enabled();
        boolean active = state != null && !state.startsWith("disabled");
        String skip = policy == null ? "worker is not part of installed campaign"
                : !enabled ? "worker disabled by control-plane policy"
                : state == null ? "worker workflow unavailable"
                : !active ? "worker workflow disabled" : null;
        ObjectNode node = MAPPER.createObjectNode();
        node.put("configured", workflow);
        node.put("matched", state != null);
        node.put("worker", name);
        node.put("policy_enabled", enabled);
        node.put("max_mode", policy == null || policy.maxMode() == null ? null : policy.maxMode().wire());
        node.put("state", state == null ? "" : state);
        node.put("eligible", skip == null);
        node.put("skip_reason", skip);
        return node;
    }

    private static ObjectNode candidate(Repository repository, Mode mode) {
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

    private static void policySource(ObjectNode node, String repository, String sha) {
        ObjectNode source = node.putObject("policy_source");
        source.put("repository", repository);
        source.put("path", POLICY_PATH);
        source.put("sha", sha);
    }

    private static void requireSha(String sha) {
        if (sha == null || !SHA.matcher(sha).matches()) {
            throw new PolicyException("workflow SHA must be a 40-character lowercase hex commit");
        }
    }
}
