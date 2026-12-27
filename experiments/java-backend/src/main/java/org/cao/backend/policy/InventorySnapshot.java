package org.cao.backend.policy;

import java.util.List;

/**
 * Bounded repository inventory evidence supplied by a reader adapter. An unavailable snapshot (non-empty
 * {@code error}) can never be admitted: required inventory evidence fails closed (specs/control-architecture.md
 * §4.5, §7).
 *
 * @param source {@code allowed_repos} (exact enrolled list) or {@code organization} (bounded scan)
 */
public record InventorySnapshot(String source, List<RepositoryInfo> repositories, String error) {
    public InventorySnapshot {
        repositories = repositories == null ? List.of() : List.copyOf(repositories);
        error = error == null ? "" : error;
    }

    public static InventorySnapshot complete(String source, List<RepositoryInfo> repositories) {
        return new InventorySnapshot(source, repositories, "");
    }

    public static InventorySnapshot unavailable(String source, String error) {
        return new InventorySnapshot(source, List.of(), error == null || error.isEmpty() ? "unavailable" : error);
    }
}
