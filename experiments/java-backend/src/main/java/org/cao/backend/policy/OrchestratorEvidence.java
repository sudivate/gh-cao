package org.cao.backend.policy;

import java.util.List;
import java.util.Set;

/**
 * Verified, caller-supplied evidence for an orchestrator precompute. The policy kernel performs no
 * discovery or network access (specs/control-architecture.md §4.6, CAO-EXE-001): a missing or
 * unavailable input fails closed instead of being inferred.
 *
 * @param inventory repositories read for the admitted scope; {@code null} means inventory was unavailable
 * @param inventoryError sanitized reason when {@code inventory} is null
 * @param configuredWorkers worker workflow slugs declared by the compiled orchestrator source
 * @param workflows control repository workflow inventory ({@code .github/workflows/<slug>.lock.yml})
 * @param dispatchMax compiled dispatch ceiling, 1..1000
 * @param safeOutputRepository requested review destination
 * @param verifiedPrivateReviewRepositories non-central destinations already verified as private
 */
public record OrchestratorEvidence(
        List<RepositoryRecord> inventory,
        String inventoryError,
        List<String> configuredWorkers,
        List<WorkflowState> workflows,
        int dispatchMax,
        String safeOutputRepository,
        Set<String> verifiedPrivateReviewRepositories) {

    /** One workflow of the control repository as reported by the Actions API. */
    public record WorkflowState(long id, String name, String path, String state) { }
}
