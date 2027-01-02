package org.cao.backend.inventory;

import java.util.List;

/**
 * Domain-owned read contract for repository inventory. Implementations own all provider transport;
 * they must throw {@link InventoryUnavailableException} rather than return partial or guessed data.
 * No implementation against live GitHub exists yet.
 */
public interface InventorySource {
    /**
     * @param organization owner whose repositories are listed when {@code allowedRepositories} is empty
     * @param allowedRepositories exact enrolled repositories to read; empty means list the organization
     * @param maxScan upper bound on returned repositories
     */
    record Query(String organization, List<String> allowedRepositories, int maxScan) { }

    /** {@code source} is {@code allowed_repos} or {@code organization}. */
    record Result(String source, List<RepositoryMetadata> repositories) { }

    Result read(Query query);
}
