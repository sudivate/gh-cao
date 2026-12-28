package org.cao.backend.inventory;

import java.util.List;

/**
 * Domain-owned read contract for repository discovery. Implementations own provider transport and
 * credentials; they must return only repositories that satisfy the query and signal incomplete
 * evidence with {@link InventoryUnavailableException} or {@link Result#truncated()}.
 */
public interface RepositoryInventory {

    /**
     * Exactly one of the two selectors is meaningful: a non-empty {@code repositories} list names the
     * exact repositories to read, otherwise every repository of {@code owner} is read (at most
     * {@code limit}).
     */
    record Query(String owner, List<String> repositories, int limit) { }

    /**
     * @param source how the repositories were selected, recorded as {@code repo_source}
     * @param truncated true when the provider had more repositories than {@code limit}
     */
    record Result(List<Repository> repositories, String source, boolean truncated) { }

    Result read(Query query);
}
