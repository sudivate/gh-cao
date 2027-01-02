package org.cao.backend.inventory;

import java.util.List;

/**
 * Domain-owned read contract for the workflows installed in the control repository. Implementations
 * must throw {@link InventoryUnavailableException} instead of returning a partial listing.
 */
public interface WorkflowCatalog {
    /** {@code state} is GitHub's workflow state, for example {@code active} or {@code disabled_manually}. */
    record Entry(long id, String name, String path, String state) { }

    List<Entry> list(String controlRepository);
}
