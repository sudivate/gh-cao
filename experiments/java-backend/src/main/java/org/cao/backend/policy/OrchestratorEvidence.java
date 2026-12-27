package org.cao.backend.policy;

import java.util.List;

/**
 * Verified read evidence for one orchestrator precompute. The planner never reads GitHub; adapters supply this.
 *
 * @param inventory repository inventory snapshot; an unavailable snapshot fails closed
 * @param configuredWorkers worker workflow slugs declared by the compiled orchestrator, in declaration order
 * @param workflows control-repository Actions workflows used to match {@code <slug>.lock.yml}
 * @param dispatchMaximum bound on dispatched workers per run (1..1000)
 * @param safeOutputRepository review destination ({@code owner/repository})
 * @param safeOutputRepositoryPrivate whether a non-central destination is private; null means unavailable
 */
public record OrchestratorEvidence(
        InventorySnapshot inventory,
        List<String> configuredWorkers,
        List<WorkflowInfo> workflows,
        int dispatchMaximum,
        String safeOutputRepository,
        Boolean safeOutputRepositoryPrivate) {
    public OrchestratorEvidence {
        configuredWorkers = configuredWorkers == null ? List.of() : List.copyOf(configuredWorkers);
        workflows = workflows == null ? null : List.copyOf(workflows);
    }
}
