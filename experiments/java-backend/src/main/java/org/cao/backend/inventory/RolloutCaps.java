package org.cao.backend.inventory;

import org.cao.backend.policy.PolicyException;

/** Effective repository cap for an orchestrator batch (specs/control-architecture.md CAO-EXE-001, §5.4). */
public final class RolloutCaps {
    private RolloutCaps() { }

    /**
     * The smallest of the policy cap, the rollout-percent cap over the batch (at least one when any candidate
     * exists) and the dispatch cap (whole workers per target that fit the dispatch maximum). No eligible worker
     * or no candidate yields zero.
     */
    public static int effectiveMaximum(int candidates, int maxRepositories, int rolloutPercent,
            int eligibleWorkers, int dispatchMaximum) {
        if (candidates < 0 || eligibleWorkers < 0 || maxRepositories < 1 || maxRepositories > 1000
                || rolloutPercent < 1 || rolloutPercent > 100 || dispatchMaximum < 1 || dispatchMaximum > 1000) {
            throw new PolicyException("cap inputs are out of range");
        }
        long percentCap = candidates == 0 ? 0 : Math.max(1, ((long) candidates * rolloutPercent + 99) / 100);
        int workersPerTarget = Math.min(eligibleWorkers, dispatchMaximum);
        int dispatchCap = workersPerTarget == 0 ? 0 : dispatchMaximum / workersPerTarget;
        return (int) Math.min(Math.min(maxRepositories, percentCap), dispatchCap);
    }
}
