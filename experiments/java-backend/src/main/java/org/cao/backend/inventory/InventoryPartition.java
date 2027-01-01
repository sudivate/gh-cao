package org.cao.backend.inventory;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.Comparator;
import java.util.HexFormat;
import java.util.List;
import java.util.Map;
import java.util.TreeMap;
import org.cao.backend.policy.ControlPolicy;
import org.cao.backend.policy.PolicyException;

/**
 * Deterministic cell/batch partition of a bounded repository inventory
 * (specs/control-architecture.md §5.3: "Inventory partitioning MUST be deterministic for the same inventory
 * and effective values"). Pure computation: no discovery, no I/O.
 *
 * @param candidates repositories of the selected batch, ordered by id
 * @param inventoryVersion {@code sha256:} digest over the de-duplicated, id-ordered inventory
 * @param inventoryRepositoryCount unique repositories in the inventory
 * @param limits the cell and batch limits that were applied
 * @param cellRepositoryCount unique repositories whose id falls in the selected cell
 * @param batchCount number of batches in the selected cell
 */
public record InventoryPartition(
        List<RepositoryRecord> candidates,
        String inventoryVersion,
        int inventoryRepositoryCount,
        ControlPolicy.Inventory limits,
        int cellRepositoryCount,
        int batchCount) {

    /** Identifier naming the exact inventory, cell and batch this partition answered. */
    public String batchId() {
        return inventoryVersion + ":cell-" + limits.cellIndex() + "-of-" + limits.cellCount()
                + ":batch-" + limits.batchIndex() + "-of-" + batchCount;
    }

    public static InventoryPartition of(ControlPolicy.Inventory limits, List<RepositoryRecord> repositories) {
        if (limits == null || repositories == null) {
            throw new PolicyException("inventory limits and evidence are required");
        }
        if (limits.cellCount() < 1 || limits.cellCount() > 1000 || limits.cellIndex() < 0
                || limits.cellIndex() >= limits.cellCount() || limits.batchSize() < 1
                || limits.batchSize() > 100_000 || limits.batchIndex() < 0) {
            throw new PolicyException("inventory cell and batch limits are out of range");
        }
        // Later evidence for the same repository id replaces earlier evidence.
        Map<Long, RepositoryRecord> unique = new TreeMap<>();
        for (RepositoryRecord repository : repositories) {
            unique.put(repository.id(), repository);
        }
        List<RepositoryRecord> sorted = unique.values().stream()
                .sorted(Comparator.comparingLong(RepositoryRecord::id)).toList();
        List<RepositoryRecord> cell = sorted.stream()
                .filter(repository -> repository.id() % limits.cellCount() == limits.cellIndex()).toList();
        int batchCount = (int) ((cell.size() + (long) limits.batchSize() - 1) / limits.batchSize());
        if (batchCount > 0 && limits.batchIndex() >= batchCount) {
            throw new PolicyException("batch-index must be smaller than the selected cell batch count ("
                    + batchCount + ")");
        }
        long from = (long) limits.batchIndex() * limits.batchSize();
        int start = (int) Math.min(from, cell.size());
        int end = (int) Math.min(from + limits.batchSize(), cell.size());
        return new InventoryPartition(List.copyOf(cell.subList(start, end)), digest(sorted), sorted.size(),
                limits, cell.size(), batchCount);
    }

    private static String digest(List<RepositoryRecord> sorted) {
        StringBuilder input = new StringBuilder();
        for (RepositoryRecord repository : sorted) {
            input.append(repository.canonicalJson()).append('\n');
        }
        try {
            byte[] hash = MessageDigest.getInstance("SHA-256").digest(input.toString().getBytes(StandardCharsets.UTF_8));
            return "sha256:" + HexFormat.of().formatHex(hash);
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }
}
