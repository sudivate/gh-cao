package org.cao.backend.policy;

import java.util.List;

/**
 * Bounded repository inventory evidence. {@code source} is {@code target_repo}, {@code allowed_repos}
 * or {@code organization}; a non-empty {@code error} means the evidence is unavailable and admission
 * fails closed rather than inferring an empty or partial set.
 */
public record InventoryEvidence(String source, List<RepositoryInfo> repositories, String error) {
    public InventoryEvidence {
        repositories = repositories == null ? List.of() : List.copyOf(repositories);
        error = error == null ? "" : error;
    }

    public static InventoryEvidence unavailable(String source, String error) {
        return new InventoryEvidence(source, List.of(), error == null || error.isEmpty() ? "unavailable" : error);
    }
}
