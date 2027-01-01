package org.cao.backend.inventory;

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
import org.cao.backend.policy.ControlPolicy;
import org.cao.backend.policy.Mode;
import org.cao.backend.policy.PolicyException;
import org.cao.backend.policy.PolicyResolver;
import org.cao.backend.policy.Resolution;
import org.cao.backend.policy.ResolutionRequest;
import org.cao.backend.policy.Role;

/**
 * Builds the orchestrator effective record of specs/control-architecture.md §6.3 and CAO-EXE-001 from
 * caller-supplied evidence: resolved policy, a bounded repository inventory, worker workflow state and the
 * review destination. It performs no discovery, credential use, dispatch or network access. Missing or
 * inconsistent evidence throws; expected denials return a record with no candidates and no workers.
 */
public final class OrchestratorRecord {
    private static final Pattern SHA = Pattern.compile("^[0-9a-f]{40}$");
    private static final Pattern REPOSITORY = Pattern.compile("^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$");
    private static final ObjectMapper MAPPER = new ObjectMapper();

    private OrchestratorRecord() { }

    /**
     * @param inventory repository metadata read by the caller; null means inventory was unavailable (fail closed)
     * @param workers compiled worker workflows and their observed state
     * @param dispatchMaximum ceiling on worker dispatches in one run (1..1000)
     * @param safeOutputRepository requested destination for review proposals
     * @param reviewRepositoryPrivate observed visibility of a non-control review destination, else null
     */
    public static ObjectNode build(ControlPolicy policy, ResolutionRequest request, List<RepositoryRecord> inventory,
            List<WorkerCandidate> workers, int dispatchMaximum, String safeOutputRepository,
            Boolean reviewRepositoryPrivate, String workflowSha, Clock clock) {
        if (request == null || request.role() != Role.ORCHESTRATOR) {
            throw new PolicyException("an orchestrator request is required");
        }
        if (workflowSha == null || !SHA.matcher(workflowSha).matches()) {
            throw new PolicyException("workflow SHA must be a 40-character lowercase hex commit");
        }
        if (dispatchMaximum < 1 || dispatchMaximum > 1000) {
            throw new PolicyException("dispatch_max must be an integer from 1 through 1000");
        }
        Resolution resolution = PolicyResolver.resolve(policy, request);
        ObjectNode node = MAPPER.createObjectNode();
        node.put("schema_version", 1);
        node.put("authorized", resolution.authorized());
        node.put("reason", resolution.reason());
        node.put("control_role", "orchestrator");
        node.put("campaign", resolution.campaign());
        node.put("worker", "");
        node.put("control_repository", resolution.controlRepository());
        node.put("workflow_sha", workflowSha);
        node.put("policy_sha256", resolution.policyDigest());
        node.put("resolved_at", Instant.now(clock).truncatedTo(ChronoUnit.SECONDS).toString());
        if (!resolution.authorized()) {
            node.put("safe_output_mode", Mode.REVIEW.wire());
            node.put("safe_output_repo", "");
            node.put("effective_max_repos", 0);
            node.putArray("candidate_repositories");
            node.putArray("worker_workflows");
            return node;
        }
        requireDestination(policy, resolution, safeOutputRepository, reviewRepositoryPrivate);
        List<WorkerCandidate> configured = WorkerCandidate.requireNonEmpty(workers);
        ControlPolicy.Campaign campaign = policy.campaigns().get(resolution.campaign());
        ControlPolicy.Inventory limits = policy.inventory();
        boolean allowedSource = !policy.scope().repositories().isEmpty();
        requireInventory(policy, request.controlRepository(), inventory, allowedSource);
        InventoryPartition partition = InventoryPartition.of(limits, inventory);

        ArrayNode workerNodes = MAPPER.createArrayNode();
        Set<String> seen = new HashSet<>();
        int eligible = 0;
        for (WorkerCandidate candidate : configured) {
            if (!seen.add(candidate.configured())) {
                throw new PolicyException("configured worker workflows must be unique");
            }
            String workerName = null;
            ControlPolicy.Worker declared = null;
            for (var entry : campaign.workers().entrySet()) {
                if (entry.getValue().workflow().equals(candidate.configured())) {
                    workerName = entry.getKey();
                    declared = entry.getValue();
                }
            }
            String skip = WorkerCandidate.skipReason(declared != null, declared != null && declared.enabled(),
                    candidate.observed());
            if (skip == null) {
                eligible++;
            }
            ObjectNode worker = workerNodes.addObject();
            worker.put("configured", candidate.configured());
            worker.put("matched", candidate.observed() != null);
            worker.put("worker", workerName);
            worker.put("policy_enabled", declared != null && declared.enabled());
            worker.put("max_mode", declared == null || declared.maxMode() == null ? null : declared.maxMode().wire());
            WorkerCandidate.Observed observed = candidate.observed();
            worker.put("state", observed == null ? "" : observed.state());
            worker.put("path", observed == null ? null : observed.path());
            worker.put("name", observed == null ? null : observed.name());
            worker.put("eligible", skip == null);
            worker.put("skip_reason", skip);
        }
        int effective = RolloutCaps.effectiveMaximum(partition.candidates().size(), resolution.maxRepositories(),
                resolution.rolloutPercent(), eligible, dispatchMaximum);

        String requested = request.safeOutputMode();
        Mode requestedMode = requested == null || requested.isEmpty() ? null : Mode.parse(requested, "safe_output_mode");
        ArrayNode candidates = MAPPER.createArrayNode();
        for (RepositoryRecord repository : partition.candidates()) {
            Mode mode = campaign.targets().getOrDefault(repository.fullName().toLowerCase(Locale.ROOT),
                    resolution.mode());
            ObjectNode candidate = repository.toNode();
            candidate.put("safe_output_mode", (requestedMode == null ? mode : mode.lesser(requestedMode)).wire());
            candidates.add(candidate);
        }
        node.put("safe_output_mode", resolution.mode().wire());
        node.put("safe_output_repo", safeOutputRepository);
        node.put("max_repos", resolution.maxRepositories());
        node.put("rollout_percent", resolution.rolloutPercent());
        node.put("effective_max_repos", effective);
        node.put("effective_rollout_percent", resolution.rolloutPercent());
        node.put("dispatch_max", dispatchMaximum);
        node.put("max_scan_repos", limits.maxScanRepositories());
        node.put("repo_source", allowedSource ? "allowed_repos" : "organization");
        node.put("repo_error", "");
        node.put("inventory_version", partition.inventoryVersion());
        node.put("inventory_repository_count", partition.inventoryRepositoryCount());
        node.put("total_repositories_scanned", partition.inventoryRepositoryCount());
        node.put("cell_count", limits.cellCount());
        node.put("cell_index", limits.cellIndex());
        node.put("cell_repository_count", partition.cellRepositoryCount());
        node.put("batch_size", limits.batchSize());
        node.put("batch_index", limits.batchIndex());
        node.put("batch_count", partition.batchCount());
        node.put("batch_id", partition.batchId());
        node.set("candidate_repositories", candidates);
        node.set("worker_workflows", workerNodes);
        return node;
    }

    /** Review goes to the control repository or a private repository; live orchestration is not target-bound. */
    private static void requireDestination(ControlPolicy policy, Resolution resolution, String destination,
            Boolean privateEvidence) {
        if (destination == null || !REPOSITORY.matcher(destination).matches()) {
            throw new PolicyException("safe_output_repo must use owner/repository form");
        }
        PolicyResolver.validateOwner(policy.scope(), resolution.controlRepository(), destination,
                "safe_output_repo");
        if (resolution.mode() == Mode.LIVE || destination.equalsIgnoreCase(resolution.controlRepository())) {
            return;
        }
        if (!Boolean.TRUE.equals(privateEvidence)) {
            throw new PolicyException("non-central review safe_output_repo must be evidenced as private");
        }
    }

    /** Evidence must match the policy's enrolled universe exactly; it is never silently truncated. */
    private static void requireInventory(ControlPolicy policy, String controlRepository,
            List<RepositoryRecord> inventory, boolean allowedSource) {
        if (inventory == null) {
            throw new PolicyException("required repository inventory is unavailable");
        }
        if (inventory.size() > policy.inventory().maxScanRepositories()) {
            throw new PolicyException("inventory exceeds max-scan-repositories");
        }
        Set<String> present = new HashSet<>();
        for (RepositoryRecord repository : inventory) {
            PolicyResolver.validateScope(policy.scope(), controlRepository, repository.fullName());
            present.add(repository.fullName().toLowerCase(Locale.ROOT));
        }
        if (allowedSource) {
            for (String enrolled : policy.scope().repositories()) {
                if (!present.contains(enrolled.toLowerCase(Locale.ROOT))) {
                    throw new PolicyException("cannot read allowed repository " + enrolled);
                }
            }
        }
    }
}
