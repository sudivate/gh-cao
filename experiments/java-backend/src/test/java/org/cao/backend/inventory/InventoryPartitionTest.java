package org.cao.backend.inventory;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertThrows;

import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import org.cao.backend.policy.ControlPolicy;
import org.cao.backend.policy.PolicyException;
import org.junit.jupiter.api.Test;

class InventoryPartitionTest {
    private static final String VECTOR_DIGEST =
            "sha256:b45a2650d7ddea1ecfde40bc426d9f555cbf644e01fe8d72eb8c72e67e2282ea";

    private static Repository repo(long id, String name) {
        return new Repository(id, name, false, false, true, null, "main");
    }

    /** Same synthetic repositories as the digest vector computed by the reference {@code inventoryDigest}. */
    private static List<Repository> vector() {
        return List.of(
                new Repository(7, "acme/seven", false, false, true, "2026-01-02T03:04:05Z", "main"),
                new Repository(2, "acme/two", true, false, false, null, "ma\"in"),
                new Repository(5, "acme/five", false, false, true, "2026-02-03T00:00:00Z", "main"),
                new Repository(9, "acme/Nine.x", false, true, true, "2025-12-31T23:59:59Z", "trunk"),
                new Repository(4, "acme/four", false, false, false, "2026-03-01T10:00:00Z", "main"));
    }

    @Test
    void versionMatchesReferenceResolverDigest() {
        InventoryPartition.Selection selection = InventoryPartition.select(vector(), ControlPolicy.Inventory.defaults());
        assertEquals(VECTOR_DIGEST, selection.version());
        assertEquals(5, selection.inventoryCount());
        assertEquals(VECTOR_DIGEST + ":cell-0-of-1:batch-0-of-1", selection.batchId());
    }

    @Test
    void cellSelectsIdModuloAndOrdersById() {
        InventoryPartition.Selection selection =
                InventoryPartition.select(vector(), new ControlPolicy.Inventory(1000, 2, 1, 100_000, 0));
        assertEquals(List.of(5L, 7L, 9L), selection.candidates().stream().map(Repository::id).toList());
        assertEquals(3, selection.cellRepositoryCount());
    }

    @Test
    void partitioningIsDeterministicAndInputOrderIndependent() {
        List<Repository> reversed = new ArrayList<>(vector());
        Collections.reverse(reversed);
        ControlPolicy.Inventory configuration = new ControlPolicy.Inventory(1000, 1, 0, 2, 1);
        assertEquals(InventoryPartition.select(vector(), configuration), InventoryPartition.select(reversed, configuration));
    }

    @Test
    void batchesSliceTheCellWithoutOverlap() {
        List<Long> seen = new ArrayList<>();
        for (int batch = 0; batch < 3; batch++) {
            InventoryPartition.Selection selection =
                    InventoryPartition.select(vector(), new ControlPolicy.Inventory(1000, 1, 0, 2, batch));
            assertEquals(3, selection.batchCount());
            selection.candidates().forEach(repository -> seen.add(repository.id()));
        }
        assertEquals(List.of(2L, 4L, 5L, 7L, 9L), seen);
    }

    @Test
    void batchIndexBeyondTheSelectedCellFailsClosed() {
        assertThrows(PolicyException.class, () -> InventoryPartition.select(
                vector(), new ControlPolicy.Inventory(1000, 1, 0, 2, 3)));
    }

    @Test
    void emptyCellHasNoBatchesAndNoCandidates() {
        InventoryPartition.Selection selection =
                InventoryPartition.select(List.of(), ControlPolicy.Inventory.defaults());
        assertEquals(0, selection.batchCount());
        assertEquals(0, selection.candidates().size());
    }

    @Test
    void duplicateIdsCollapseToTheLastObservation() {
        InventoryPartition.Selection selection = InventoryPartition.select(
                List.of(repo(3, "acme/old"), repo(3, "acme/new")), ControlPolicy.Inventory.defaults());
        assertEquals(1, selection.inventoryCount());
        assertEquals("acme/new", selection.candidates().get(0).fullName());
    }

    @Test
    void malformedRepositoryMetadataIsRejected() {
        assertThrows(InventoryUnavailableException.class, () -> repo(0, "acme/x"));
        assertThrows(InventoryUnavailableException.class, () -> repo(1, "not-a-repo"));
    }
}
