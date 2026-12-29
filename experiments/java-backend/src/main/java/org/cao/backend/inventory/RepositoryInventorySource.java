package org.cao.backend.inventory;

import java.util.List;
import java.util.Optional;

/**
 * Domain-owned, read-only repository evidence contract. An adapter (for example one backed by the
 * GitHub REST API with a job-scoped credential) implements it; the resolver discovers repositories
 * no other way. Implementations throw {@link InventoryUnavailableException} instead of returning
 * partial or guessed data. No production adapter exists in this experiment yet.
 */
public interface RepositoryInventorySource {
    /** Reads exactly one repository by full name; empty means it does not exist or is not visible. */
    Optional<RepositoryMetadata> get(String fullName);

    /** Lists the repositories of one owner, returning at most {@code limit} entries. */
    OwnerListing listOwnerRepositories(String owner, int limit);

    /** {@code truncated} is true when the owner has more repositories than were returned. */
    record OwnerListing(List<RepositoryMetadata> repositories, boolean truncated) {
        public OwnerListing {
            repositories = List.copyOf(repositories);
        }
    }
}
