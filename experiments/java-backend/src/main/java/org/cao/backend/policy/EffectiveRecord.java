package org.cao.backend.policy;

import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.time.Clock;
import java.time.Instant;
import java.time.temporal.ChronoUnit;
import java.util.regex.Pattern;

/**
 * Builds the derived effective record of specs/control-architecture.md §6.3 for workers and for denials.
 * Authorized orchestrator records need inventory evidence and are built by {@link OrchestratorPlanner};
 * standalone records are not implemented and rejected explicitly.
 */
public final class EffectiveRecord {
    public static final int SCHEMA_VERSION = 1;
    private static final Pattern SHA = Pattern.compile("^[0-9a-f]{40}$");
    private static final ObjectMapper MAPPER = new ObjectMapper();

    private EffectiveRecord() { }

    public static ObjectNode build(ControlPolicy policy, Resolution resolution, DispatchEnvelope parent,
            String workflowSha, Clock clock) {
        requireSha(workflowSha);
        if (resolution.role() == Role.ORCHESTRATOR && resolution.authorized()) {
            throw new PolicyException("authorized orchestrator records require inventory evidence; use OrchestratorPlanner");
        }
        if (resolution.role() == Role.ORCHESTRATOR) {
            return deniedOrchestrator(resolution, workflowSha, clock);
        }
        if (resolution.authorized() && parent == null) {
            throw new PolicyException("an authorized worker record requires the dispatch envelope");
        }
        ObjectNode node = MAPPER.createObjectNode();
        common(node, resolution, "worker", workflowSha, clock);
        node.put("worker", resolution.worker());
        node.put("target_repo", resolution.targetRepository());
        node.put("safe_output_repo", resolution.authorized() ? resolution.targetRepository() : "");
        ControlPolicy.Worker worker = policy.campaigns().get(resolution.campaign()) == null ? null
                : policy.campaigns().get(resolution.campaign()).workers().get(resolution.worker());
        node.put("worker_enabled", worker != null && worker.enabled());
        node.put("worker_max_mode", worker == null || worker.maxMode() == null ? "" : worker.maxMode().wire());
        if (resolution.authorized()) {
            ObjectNode envelope = node.putObject("dispatch_envelope");
            envelope.put("mode", parent.mode().wire());
            envelope.put("max_repositories", parent.maxRepositories());
            envelope.put("rollout_percent", parent.rolloutPercent());
            envelope.put("policy_sha256", parent.policyDigest());
        }
        node.putArray("candidate_repositories");
        node.putArray("worker_workflows");
        return node;
    }

    private static ObjectNode deniedOrchestrator(Resolution resolution, String workflowSha, Clock clock) {
        ObjectNode node = MAPPER.createObjectNode();
        common(node, resolution, "orchestrator", workflowSha, clock);
        node.put("worker", "");
        node.put("target_repo", "");
        node.put("safe_output_repo", "");
        node.putArray("candidate_repositories");
        node.putArray("worker_workflows");
        return node;
    }

    /** Provenance shared by every record: status, identity, control repository, revisions, caps and time. */
    static void common(ObjectNode node, Resolution resolution, String role, String workflowSha, Clock clock) {
        node.put("schema_version", SCHEMA_VERSION);
        node.put("authorized", resolution.authorized());
        node.put("reason", resolution.reason());
        node.put("control_role", role);
        node.put("campaign", resolution.campaign());
        node.put("safe_output_mode", resolution.mode().wire());
        node.put("control_repository", resolution.controlRepository());
        node.put("workflow_sha", workflowSha);
        node.put("policy_sha256", resolution.policyDigest());
        node.put("effective_max_repos", resolution.maxRepositories());
        node.put("effective_rollout_percent", resolution.rolloutPercent());
        node.put("resolved_at", Instant.now(clock).truncatedTo(ChronoUnit.SECONDS).toString());
    }

    static void requireSha(String workflowSha) {
        if (workflowSha == null || !SHA.matcher(workflowSha).matches()) {
            throw new PolicyException("workflow SHA must be a 40-character lowercase hex commit");
        }
    }
}
