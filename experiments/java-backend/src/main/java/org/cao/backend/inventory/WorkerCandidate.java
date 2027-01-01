package org.cao.backend.inventory;

import java.util.List;
import java.util.Locale;
import java.util.regex.Pattern;
import org.cao.backend.policy.PolicyException;

/**
 * A worker workflow the compiled orchestrator may dispatch, with the workflow state the caller observed.
 *
 * @param configured compiled workflow slug named by the orchestrator source
 * @param observed evidence of the matching workflow in the control repository, or null when none matched
 */
public record WorkerCandidate(String configured, Observed observed) {
    private static final Pattern SLUG = Pattern.compile("^[a-z0-9]+(?:-[a-z0-9]+)*$");

    public WorkerCandidate {
        if (configured == null || !SLUG.matcher(configured).matches()) {
            throw new PolicyException("configured worker workflow must be a kebab-case slug");
        }
    }

    /** Workflow listing evidence; {@code state} follows the GitHub workflow state vocabulary. */
    public record Observed(long id, String name, String path, String state) {
        public Observed {
            if (path == null || state == null) {
                throw new PolicyException("workflow evidence requires a path and state");
            }
        }

        boolean active() {
            return !state.toLowerCase(Locale.ROOT).startsWith("disabled");
        }
    }

    /** Workers are dispatchable only when declared and enabled by policy and active in the control repository. */
    static String skipReason(boolean declared, boolean policyEnabled, Observed observed) {
        if (!declared) {
            return "worker is not part of installed campaign";
        }
        if (!policyEnabled) {
            return "worker disabled by control-plane policy";
        }
        if (observed == null) {
            return "worker workflow unavailable";
        }
        return observed.active() ? null : "worker workflow disabled";
    }

    static List<WorkerCandidate> requireNonEmpty(List<WorkerCandidate> workers) {
        if (workers == null || workers.isEmpty()) {
            throw new PolicyException("an orchestrator requires at least one configured worker workflow");
        }
        return workers;
    }
}
