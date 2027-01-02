package org.cao.backend.policy;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ArrayNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.time.Clock;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.regex.Pattern;
import org.cao.backend.inventory.InventoryPartition;
import org.cao.backend.inventory.InventorySource;
import org.cao.backend.inventory.InventoryUnavailableException;
import org.cao.backend.inventory.RepositoryMetadata;
import org.cao.backend.inventory.WorkflowCatalog;

/**
 * Builds the authorized orchestrator effective record of specs/control-architecture.md §6.3:
 * inventory version and batch identity, configured and effective caps, repository discovery status,
 * the bounded candidate list, and eligible worker workflows with skip reasons.
 *
 * <p>The candidate list and caps are authoritative for consumers (§6.3); nothing here dispatches.
 * Inventory or catalog failure throws and produces no record, so no caller can continue with guessed data.
 */
public final class OrchestratorPlanner {
    private static final Pattern SHA = Pattern.compile("^[0-9a-f]{40}$");
    private static final Pattern REPOSITORY = Pattern.compile("^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$");
    private static final String POLICY_PATH = ".github/workflows/cao.json";
    private static final ObjectMapper MAPPER = new ObjectMapper();

    private final InventorySource inventory;
    private final WorkflowCatalog catalog;
    private final Clock clock;

    public OrchestratorPlanner(InventorySource inventory, WorkflowCatalog catalog, Clock clock) {
        this.inventory = inventory;
        this.catalog = catalog;
        this.clock = clock;
    }

    /**
     * @param configuredWorkflows worker workflow ids declared by the compiled orchestrator workflow
     * @param dispatchMaximum total dispatches the orchestrator may emit, 1..1000
     * @param safeOutputRepository review destination; only the control repository is accepted for review
     */
    public record Input(String workflowSha, List<String> configuredWorkflows, int dispatchMaximum,
            String safeOutputRepository) { }

    public ObjectNode plan(ControlPolicy policy, ResolutionRequest request, Resolution resolution, Input input) {
        if (resolution.role() != Role.ORCHESTRATOR || !resolution.authorized()) {
            throw new PolicyException("an orchestrator plan requires an authorized orchestrator resolution");
        }
        if (input.workflowSha() == null || !SHA.matcher(input.workflowSha()).matches()) {
            throw new PolicyException("workflow SHA must be a 40-character lowercase hex commit");
        }
        if (input.configuredWorkflows() == null || input.configuredWorkflows().isEmpty()) {
            throw new PolicyException("an orchestrator requires at least one declared worker workflow");
        }
        if (input.dispatchMaximum() < 1 || input.dispatchMaximum() > 1000) {
            throw new PolicyException("dispatch_max must be an integer from 1 through 1000");
        }
        String control = resolution.controlRepository();
        String destination = validateDestination(policy, resolution, input.safeOutputRepository());
        ControlPolicy.Campaign campaign = policy.campaigns().get(resolution.campaign());
        ControlPolicy.Inventory bounds = policy.inventory();
        List<String> allowed = policy.scope().repositories();
        if (allowed.size() > bounds.maxScanRepositories()) {
            throw new PolicyException("allowed repositories exceed control-plane.inventory.max-scan-repositories");
        }

        String organization = control.substring(0, control.indexOf('/'));
        InventorySource.Result read = inventory.read(
                new InventorySource.Query(organization, allowed, bounds.maxScanRepositories()));
        if (read.repositories().size() > bounds.maxScanRepositories()) {
            throw new InventoryUnavailableException("inventory exceeded the requested scan bound");
        }
        for (RepositoryMetadata repository : read.repositories()) {
            if (!PolicyResolver.inScope(policy.scope(), control, repository.fullName())) {
                throw new PolicyException("inventory returned a repository outside the policy scope");
            }
        }
        InventoryPartition partition = InventoryPartition.of(read.repositories(), bounds.cellCount(),
                bounds.cellIndex(), bounds.batchSize(), bounds.batchIndex(), false);

        List<WorkflowCatalog.Entry> installed = catalog.list(control);
        ArrayNode workers = MAPPER.createArrayNode();
        int eligible = 0;
        for (String configured : input.configuredWorkflows()) {
            ObjectNode entry = workerEntry(campaign, installed, configured);
            eligible += entry.get("eligible").asBoolean() ? 1 : 0;
            workers.add(entry);
        }

        int candidates = partition.candidates().size();
        int percentCap = candidates == 0 ? 0 : Math.max(1, (int) Math.ceil(candidates * resolution.rolloutPercent() / 100.0));
        int perTarget = Math.min(eligible, input.dispatchMaximum());
        int dispatchCap = perTarget == 0 ? 0 : input.dispatchMaximum() / perTarget;
        int effective = Math.min(resolution.maxRepositories(), Math.min(percentCap, dispatchCap));

        ObjectNode node = EffectiveRecord.common(resolution, input.workflowSha(), clock);
        node.put("safe_output_repo", destination);
        node.put("effective_max_repos", effective);
        node.put("enabled", campaign.enabled());
        node.put("organization", organization);
        node.put("max_repos", resolution.maxRepositories());
        node.put("max_scan_repos", bounds.maxScanRepositories());
        node.put("dispatch_max", input.dispatchMaximum());
        node.put("rollout_percent", resolution.rolloutPercent());
        node.put("repo_source", read.source());
        node.put("repo_error", "");
        ObjectNode source = node.putObject("policy_source");
        source.put("repository", control);
        source.put("path", POLICY_PATH);
        source.put("sha", input.workflowSha());
        node.put("inventory_version", partition.version());
        node.put("inventory_repository_count", partition.repositoryCount());
        node.put("cell_count", partition.cellCount());
        node.put("cell_index", partition.cellIndex());
        node.put("cell_repository_count", partition.cellRepositoryCount());
        node.put("batch_size", partition.batchSize());
        node.put("batch_index", partition.batchIndex());
        node.put("batch_count", partition.batchCount());
        node.put("batch_id", partition.batchId());
        node.put("total_repositories_scanned", partition.repositoryCount());
        ArrayNode list = node.putArray("candidate_repositories");
        for (RepositoryMetadata repository : partition.candidates()) {
            list.add(candidate(campaign, request, resolution, repository));
        }
        node.set("worker_workflows", workers);
        return node;
    }

    private static String validateDestination(ControlPolicy policy, Resolution resolution, String destination) {
        String control = resolution.controlRepository();
        if (destination == null || !REPOSITORY.matcher(destination).matches()) {
            throw new PolicyException("safe_output_repo must use owner/repository form");
        }
        if (!PolicyResolver.ownerAllowed(policy.scope(), control, destination)) {
            throw new PolicyException("safe_output_repo owner is outside control-plane.scope.allowed-owners");
        }
        if (resolution.mode() == Mode.REVIEW && !destination.equalsIgnoreCase(control)) {
            throw new PolicyException("non-central review destinations need private-repository verification,"
                    + " which is not implemented");
        }
        return destination;
    }

    private static ObjectNode workerEntry(ControlPolicy.Campaign campaign, List<WorkflowCatalog.Entry> installed,
            String configured) {
        Map.Entry<String, ControlPolicy.Worker> declared = campaign.workers().entrySet().stream()
                .filter(entry -> entry.getValue().workflow().equals(configured)).findFirst().orElse(null);
        ControlPolicy.Worker policy = declared == null ? null : declared.getValue();
        String workerName = declared == null ? null : declared.getKey();
        WorkflowCatalog.Entry match = installed.stream()
                .filter(entry -> (".github/workflows/" + configured + ".lock.yml").equals(entry.path()))
                .findFirst().orElse(null);
        boolean enabled = policy != null && policy.enabled();
        boolean active = match != null && !match.state().startsWith("disabled");
        String skip = policy == null ? "worker is not part of installed campaign"
                : !enabled ? "worker disabled by control-plane policy"
                : match == null ? "worker workflow unavailable"
                : !active ? "worker workflow disabled" : null;
        ObjectNode node = MAPPER.createObjectNode();
        node.put("configured", configured);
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
            node.put("state", match.state());
        }
        node.put("eligible", skip == null);
        node.put("skip_reason", skip);
        return node;
    }

    /** Target mode overrides the campaign mode but can only be lowered by the dispatch request. */
    private static ObjectNode candidate(ControlPolicy.Campaign campaign, ResolutionRequest request,
            Resolution resolution, RepositoryMetadata repository) {
        Mode target = campaign.targets().get(repository.fullName().toLowerCase(Locale.ROOT));
        Mode mode = target == null ? resolution.mode() : target;
        if (target != null && request.safeOutputMode() != null && !request.safeOutputMode().isEmpty()) {
            mode = mode.lesser(Mode.parse(request.safeOutputMode(), "safe_output_mode"));
        }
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

    /** Exposed for tests: the list form of candidate repository names. */
    public static List<String> names(ObjectNode record) {
        List<String> names = new ArrayList<>();
        record.get("candidate_repositories").forEach(node -> names.add(node.get("full_name").asText()));
        return names;
    }
}
