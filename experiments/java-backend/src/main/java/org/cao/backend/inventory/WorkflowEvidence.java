package org.cao.backend.inventory;

/** One installed workflow of the control repository, as reported by the workflow catalog. */
public record WorkflowEvidence(long id, String name, String path, String state) {
    public boolean active() {
        return state != null && !state.startsWith("disabled");
    }
}
