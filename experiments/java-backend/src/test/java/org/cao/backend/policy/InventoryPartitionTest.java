package org.cao.backend.policy;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;
import org.junit.jupiter.api.Test;

class InventoryPartitionTest {
    // Digests produced by inventoryDigest() in .github/workflows/shared/control.mjs for the same records.
    private static final String FOUR_DIGEST =
            "sha256:d0f45bee8592ee5cef5389c1e37b12e0f2b6f2501e06308be272ec619417db21";
    private static final String EMPTY_DIGEST =
            "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855";
    private static final String WEB_DIGEST =
            "sha256:31e62afe9468b4fdcf60a421414bf747dd3d780e90970f03f2a119411d16aef0";

    private static final RepositoryRecord WEB =
            new RepositoryRecord(30, "acme/web", false, false, true, "2026-01-02T03:04:05Z", "main");
    private static final RepositoryRecord PAYMENTS =
            new RepositoryRecord(10, "acme/payments-api", false, false, true, null, "ma\"in\n<&>\u2028");
    private static final RepositoryRecord LEGACY =
            new RepositoryRecord(21, "acme/legacy", true, false, false, "2025-12-31T23:59:59Z", "trunk");
    private static final RepositoryRecord DOCS =
            new RepositoryRecord(7, "acme/Docs", false, true, false, "2026-02-03T00:00:00Z", "main");

    private static ControlPolicy.Inventory limits(int cells, int cell, int size, int batch) {
        return new ControlPolicy.Inventory(1000, cells, cell, size, batch);
    }

    @Test
    void versionMatchesJavaScriptDigestIndependentOfInputOrderAndDuplicates() {
        InventoryPartition a = InventoryPartition.of(List.of(WEB, PAYMENTS, LEGACY, DOCS), ControlPolicy.Inventory.DEFAULT);
        InventoryPartition b = InventoryPartition.of(
                List.of(DOCS, LEGACY, WEB, PAYMENTS, WEB), ControlPolicy.Inventory.DEFAULT);
        assertEquals(FOUR_DIGEST, a.inventoryVersion());
        assertEquals(a, b);
        assertEquals(4, a.inventoryRepositoryCount());
        assertEquals(EMPTY_DIGEST, InventoryPartition.of(List.of(), ControlPolicy.Inventory.DEFAULT).inventoryVersion());
        assertEquals(WEB_DIGEST, InventoryPartition.of(List.of(WEB), ControlPolicy.Inventory.DEFAULT).inventoryVersion());
    }

    @Test
    void cellsPartitionByIdModuloAndBatchesSliceTheCell() {
        List<RepositoryRecord> all = List.of(WEB, PAYMENTS, LEGACY, DOCS); // ids 30,10,21,7
        InventoryPartition first = InventoryPartition.of(all, limits(2, 0, 1, 0));
        InventoryPartition second = InventoryPartition.of(all, limits(2, 0, 1, 1));
        assertEquals(2, first.cellRepositoryCount());
        assertEquals(2, first.batchCount());
        assertEquals(List.of(PAYMENTS), first.candidates());
        assertEquals(List.of(WEB), second.candidates());
        assertEquals(FOUR_DIGEST + ":cell-0-of-2:batch-1-of-2", second.batchId());
        InventoryPartition odd = InventoryPartition.of(all, limits(2, 1, 10, 0));
        assertEquals(List.of(DOCS, LEGACY), odd.candidates());
    }

    @Test
    void everyRepositoryLandsInExactlyOneCellAndBatch() {
        List<RepositoryRecord> many = new ArrayList<>();
        for (int id = 1; id <= 25; id++) {
            many.add(new RepositoryRecord(id, "acme/r" + id, false, false, true, null, "main"));
        }
        List<Long> seen = new ArrayList<>();
        for (int cell = 0; cell < 3; cell++) {
            InventoryPartition first = InventoryPartition.of(many, limits(3, cell, 4, 0));
            for (int batch = 0; batch < first.batchCount(); batch++) {
                InventoryPartition p = InventoryPartition.of(many, limits(3, cell, 4, batch));
                assertTrue(p.candidates().size() <= 4);
                p.candidates().forEach(r -> seen.add(r.id()));
            }
        }
        assertEquals(25, seen.size());
        assertEquals(25, seen.stream().distinct().count());
    }

    @Test
    void batchIndexBeyondCellFailsClosedButEmptyCellIsEmpty() {
        PolicyException e = assertThrows(PolicyException.class,
                () -> InventoryPartition.of(List.of(WEB, PAYMENTS), limits(1, 0, 10, 1)));
        assertTrue(e.getMessage().contains("batch count (1)"));
        InventoryPartition empty = InventoryPartition.of(List.of(WEB), limits(2, 1, 10, 0));
        assertEquals(0, empty.batchCount());
        assertTrue(empty.candidates().isEmpty());
    }

    @Test
    void conflictingDuplicatesAndOversizedInventoryAreRejected() {
        RepositoryRecord changed = new RepositoryRecord(30, "acme/web", true, false, true, null, "main");
        assertThrows(PolicyException.class,
                () -> InventoryPartition.of(List.of(WEB, changed), ControlPolicy.Inventory.DEFAULT));
        assertThrows(PolicyException.class, () -> InventoryPartition.of(
                List.of(WEB, PAYMENTS), new ControlPolicy.Inventory(1, 1, 0, 10, 0)));
        assertThrows(PolicyException.class, () -> new RepositoryRecord(0, "acme/web", false, false, false, null, null));
        assertThrows(PolicyException.class, () -> new RepositoryRecord(1, "acme", false, false, false, null, null));
    }

    @Test
    void policyParsesInventoryBoundsAndRejectsInvalidValues() {
        ControlPolicy ok = parse("{\"max-scan-repositories\":50,\"cell-count\":4,\"cell-index\":3,"
                + "\"batch-size\":10,\"batch-index\":2}");
        assertEquals(new ControlPolicy.Inventory(50, 4, 3, 10, 2), ok.inventory());
        assertEquals(ControlPolicy.Inventory.DEFAULT, parse("{}").inventory());
        for (String bad : List.of("{\"cell-count\":2,\"cell-index\":2}", "{\"cell-count\":1001}",
                "{\"max-scan-repositories\":100001}", "{\"batch-size\":0}", "{\"batch-index\":-1}",
                "{\"cell-index\":\"0\"}", "{\"unknown\":1}", "[]")) {
            assertThrows(PolicyException.class, () -> parse(bad), bad);
        }
        assertFalse(ok.inventory().equals(ControlPolicy.Inventory.DEFAULT));
    }

    private static ControlPolicy parse(String inventory) {
        return PolicyParser.parse(("{\"version\":1,\"control-plane\":{\"inventory\":" + inventory + "}}")
                .getBytes(StandardCharsets.UTF_8));
    }
}
