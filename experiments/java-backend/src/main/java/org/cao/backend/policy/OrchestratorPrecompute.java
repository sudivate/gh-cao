package org.cao.backend.policy;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ArrayNode;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.time.Clock;
import java.time.Instant;
import java.time.temporal.ChronoUnit;
import java.util.HashSet;
import java.util.List;
import java.util.Locale;
import java.util.Set;
import java.util.regex.Pattern;

/**
 * Orchestrator effective record (specs/control-architecture.md §4.4, §6.3; T-RES-006/007 orchestrator
 * half). Combines the resolved rollout envelope with bounded, deterministic inventory partitioning and
 * eligible worker workflows. The record is authoritative for consumers; it grants nothing persistent.
 */
public final class OrchestratorPrecompute {
    private static final Pattern SHA = Pattern.compile("^[0-9a-f]{40}$");
    private static final Pattern SLUG = Pattern.compile("^[a-z0-9]+(?:-[a-z0-9]+)*$");
    private static final Pattern REPOSITORY = Pattern.compile("^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$");
    private static final ObjectMapper MAPPER = new ObjectMapper();

    private OrchestratorPrecompute() { }

    public static ObjectNode build(ControlPolicy policy, ResolutionRequest request, OrchestratorEvidence evidence,
            String workflowSha, Clock clock) {
        if (policy == null || request == null || evidence == null || clock == null) {
            throw new PolicyException("policy, request, evidence and clock are required");
        }
        if (request.role() != Role.ORCHESTRATOR) {
            throw new PolicyException("only orchestrators use the orchestrator precompute");
        }
        if (workflowSha == null || !SHA.matcher(workflowSha).matches()) {
            throw new PolicyException("workflow SHA must be a 40-character lowercase hex commit");
        }
        Resolution resolution = PolicyResolver.resolve(policy, request);
        ObjectNode node = base(resolution, workflowSha, clock);
        if (!resolution.authorized()) {
            return deny(node, resolution.reason(), "complete");
        }
        validateEvidence(evidence);
        ControlPolicy.Campaign campaign = policy.campaigns().get(resolution.campaign());
        requireDestination(resolution, evidence);
        validateWorkers(evidence);
        validateInventoryScope(policy, request, evidence);

        node.put("safe_output_repo", evidence.safeOutputRepository());
        node.put("max_repos", resolution.maxRepositories());
        node.put("rollout_percent", resolution.rolloutPercent());
        node.put("dispatch_max", evidence.dispatchMax());
        node.put("max_scan_repos", policy.inventory().maxScanRepositories());
        node.put("repo_source", policy.scope().repositories().isEmpty() ? "organization" : "allowed_repos");
        if (evidence.inventory() == null) {
            // Policy admitted the run but required evidence is missing: block activation, never infer a set.
            node.put("reason", "inventory-unavailable");
            node.put("activation_ready", false);
            node.put("inventory_status", "incomplete");
            node.put("repo_error", evidence.inventoryError() == null ? "" : evidence.inventoryError());
            node.put("effective_max_repos", 0);
            node.putArray("candidate_repositories");
            node.putArray("worker_workflows");
            return node;
        }
        InventoryPartition partition = InventoryPartition.of(evidence.inventory(), policy.inventory());
        ArrayNode workers = workerWorkflows(campaign, evidence);
        long eligible = 0;
        for (var worker : workers) {
            if (worker.get("eligible").asBoolean()) {
                eligible++;
            }
        }
        int candidateCount = partition.candidates().size();
        int percentCap = candidateCount == 0 ? 0
                : Math.max(1, (candidateCount * resolution.rolloutPercent() + 99) / 100);
        int workersPerTarget = (int) Math.min(eligible, evidence.dispatchMax());
        int dispatchCap = workersPerTarget == 0 ? 0 : evidence.dispatchMax() / workersPerTarget;
        int effective = Math.min(resolution.maxRepositories(), Math.min(percentCap, dispatchCap));

        node.put("effective_max_repos", effective);
        node.put("repo_error", "");
        node.put("inventory_version", partition.inventoryVersion());
        node.put("inventory_repository_count", partition.inventoryRepositoryCount());
        node.put("total_repositories_scanned", partition.inventoryRepositoryCount());
        node.put("cell_count", partition.cellCount());
        node.put("cell_index", partition.cellIndex());
        node.put("cell_repository_count", partition.cellRepositoryCount());
        node.put("batch_size", partition.batchSize());
        node.put("batch_index", partition.batchIndex());
        node.put("batch_count", partition.batchCount());
        node.put("batch_id", partition.batchId());
        ArrayNode candidates = node.putArray("candidate_repositories");
        for (RepositoryRecord repository : partition.candidates()) {
            candidates.add(candidate(repository, campaign, resolution, request));
        }
        node.set("worker_workflows", workers);
        if (candidateCount == 0) {
            node.put("reason", "no-admitted-candidates");
            node.put("activation_ready", false);
            node.put("inventory_status", "complete");
            return node;
        }
        node.put("activation_ready", true);
        node.put("inventory_status", "complete");
        return node;
    }

    private static ObjectNode base(Resolution resolution, String workflowSha, Clock clock) {
        ObjectNode node = MAPPER.createObjectNode();
        node.put("schema_version", EffectiveRecord.SCHEMA_VERSION);
        node.put("authorized", resolution.authorized());
        node.put("reason", resolution.reason());
        node.put("control_role", "orchestrator");
        node.put("campaign", resolution.campaign());
        node.put("worker", "");
        node.put("safe_output_mode", resolution.mode().wire());
        node.put("control_repository", resolution.controlRepository());
        node.put("workflow_sha", workflowSha);
        node.put("policy_sha256", resolution.policyDigest());
        node.put("resolved_at", Instant.now(clock).truncatedTo(ChronoUnit.SECONDS).toString());
        return node;
    }

    private static ObjectNode deny(ObjectNode node, String reason, String status) {
        node.put("reason", reason);
        node.put("safe_output_repo", "");
        node.put("effective_max_repos", 0);
        node.put("activation_ready", false);
        node.put("inventory_status", status);
        node.putArray("candidate_repositories");
        node.putArray("worker_workflows");
        return node;
    }

    private static void validateEvidence(OrchestratorEvidence evidence) {
        if (evidence.dispatchMax() < 1 || evidence.dispatchMax() > 1000) {
            throw new PolicyException("dispatch_max must be an integer from 1 through 1000");
        }
        if (evidence.configuredWorkers() == null || evidence.configuredWorkers().isEmpty()) {
            throw new PolicyException("an orchestrator requires at least one compiled worker workflow");
        }
        if (evidence.workflows() == null || evidence.verifiedPrivateReviewRepositories() == null) {
            throw new PolicyException("workflow inventory and destination evidence are required");
        }
    }

    private static void validateWorkers(OrchestratorEvidence evidence) {
        Set<String> seen = new HashSet<>();
        for (String worker : evidence.configuredWorkers()) {
            if (worker == null || !SLUG.matcher(worker).matches() || !seen.add(worker)) {
                throw new PolicyException("configured workers must be unique kebab-case workflow slugs");
            }
        }
    }

    /** Review destinations must be the control repository or a verified-private repository (§4.1). */
    private static void requireDestination(Resolution resolution, OrchestratorEvidence evidence) {
        String destination = evidence.safeOutputRepository();
        if (destination == null || !REPOSITORY.matcher(destination).matches()) {
            throw new PolicyException("safe_output_repo must use owner/repository form");
        }
        if (resolution.mode() == Mode.REVIEW && !destination.equalsIgnoreCase(resolution.controlRepository())
                && evidence.verifiedPrivateReviewRepositories().stream().noneMatch(destination::equalsIgnoreCase)) {
            throw new PolicyException("non-central review safe_output_repo must be verified private");
        }
    }

    private static void validateInventoryScope(ControlPolicy policy, ResolutionRequest request,
            OrchestratorEvidence evidence) {
        ControlPolicy.Scope scope = policy.scope();
        if (evidence.safeOutputRepository() != null) {
            String owner = evidence.safeOutputRepository().substring(0, evidence.safeOutputRepository().indexOf('/'));
            List<String> owners = scope.owners().isEmpty()
                    ? List.of(request.controlRepository().substring(0, request.controlRepository().indexOf('/')))
                    : scope.owners();
            if (owners.stream().noneMatch(candidate -> candidate.equalsIgnoreCase(owner))) {
                throw new PolicyException("safe_output_repo owner is outside control-plane.scope.allowed-owners");
            }
        }
        if (scope.repositories().size() > policy.inventory().maxScanRepositories()) {
            throw new PolicyException("allowed repositories exceed max-scan-repositories");
        }
        if (evidence.inventory() != null) {
            for (RepositoryRecord repository : evidence.inventory()) {
                PolicyResolver.validateScope(scope, request.controlRepository(), repository.fullName());
            }
        }
    }

    private static ArrayNode workerWorkflows(ControlPolicy.Campaign campaign, OrchestratorEvidence evidence) {
        ArrayNode out = MAPPER.createArrayNode();
        for (String configured : evidence.configuredWorkers()) {
            String path = ".github/workflows/" + configured + ".lock.yml";
            OrchestratorEvidence.WorkflowState match = evidence.workflows().stream()
                    .filter(candidate -> path.equals(candidate.path())).findFirst().orElse(null);
            String workerName = null;
            ControlPolicy.Worker policy = null;
            for (var entry : campaign.workers().entrySet()) {
                if (entry.getValue().workflow().equals(configured)) {
                    workerName = entry.getKey();
                    policy = entry.getValue();
                }
            }
            boolean enabled = policy != null && policy.enabled();
            boolean active = match != null && (match.state() == null || !match.state().startsWith("disabled"));
            boolean eligible = enabled && active;
            String skip = policy == null ? "worker is not part of installed campaign"
                    : !enabled ? "worker disabled by control-plane policy"
                    : match == null ? "worker workflow unavailable"
                    : !active ? "worker workflow disabled" : null;
            ObjectNode worker = out.addObject();
            worker.put("configured", configured);
            worker.put("matched", match != null);
            worker.put("worker", workerName);
            worker.put("policy_enabled", enabled);
            if (policy == null || policy.maxMode() == null) {
                worker.putNull("max_mode");
            } else {
                worker.put("max_mode", policy.maxMode().wire());
            }
            if (match == null) {
                worker.putNull("id");
                worker.putNull("name");
                worker.putNull("path");
            } else {
                worker.put("id", match.id());
                worker.put("name", match.name());
                worker.put("path", match.path());
            }
            worker.put("state", match == null || match.state() == null ? "" : match.state());
            worker.put("eligible", eligible);
            if (skip == null) {
                worker.putNull("skip_reason");
            } else {
                worker.put("skip_reason", skip);
            }
        }
        return out;
    }

    private static ObjectNode candidate(RepositoryRecord repository, ControlPolicy.Campaign campaign,
            Resolution resolution, ResolutionRequest request) {
        Mode mode = resolution.mode();
        Mode target = campaign.targets().get(repository.fullName().toLowerCase(Locale.ROOT));
        if (target != null) {
            mode = request.safeOutputMode() == null || request.safeOutputMode().isEmpty()
                    ? target : target.lesser(resolution.mode());
        }
        ObjectNode node = MAPPER.createObjectNode();
        node.put("id", repository.id());
        node.put("full_name", repository.fullName());
        node.put("archived", repository.archived());
        node.put("disabled", repository.disabled());
        node.put("private", repository.isPrivate());
        if (repository.pushedAt() == null) {
            node.putNull("pushed_at");
        } else {
            node.put("pushed_at", repository.pushedAt());
        }
        if (repository.defaultBranch() == null) {
            node.putNull("default_branch");
        } else {
            node.put("default_branch", repository.defaultBranch());
        }
        node.put("safe_output_mode", mode.wire());
        return node;
    }
}
