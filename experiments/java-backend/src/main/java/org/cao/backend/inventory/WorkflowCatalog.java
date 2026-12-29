package org.cao.backend.inventory;

import java.util.List;

/**
 * Domain-owned, read-only evidence of which workflows are installed in the control repository.
 * Implementations throw {@link InventoryUnavailableException} when the catalog cannot be read completely.
 */
public interface WorkflowCatalog {
    List<WorkflowEvidence> list(String controlRepository);
}
