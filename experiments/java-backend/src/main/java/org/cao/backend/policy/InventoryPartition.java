package org.cao.backend.policy;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HexFormat;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/**
 * Deterministic inventory partitioning (specs/control-architecture.md §5.3: "Inventory partitioning MUST be
 * deterministic for the same inventory and effective values"). Repositories are de-duplicated by id, sorted by id,
 * filtered to one cell by {@code id % cell-count}, then sliced into one batch.
 */
public record InventoryPartition(
        List<RepositoryInfo> candidates,
        String version,
        int inventoryRepositoryCount,
        int cellCount,
        int cellIndex,
        int cellRepositoryCount,
        int batchSize,
        int batchIndex,
        int batchCount) {

    public InventoryPartition {
        candidates = List.copyOf(candidates);
    }

    public String batchId() {
        return version + ":cell-" + cellIndex + "-of-" + cellCount + ":batch-" + batchIndex + "-of-" + batchCount;
    }

    public static InventoryPartition of(List<RepositoryInfo> repositories, ControlPolicy.Inventory inventory) {
        Map<Long, RepositoryInfo> unique = new LinkedHashMap<>();
        for (RepositoryInfo repository : repositories) {
            unique.put(repository.id(), repository);
        }
        List<RepositoryInfo> sorted = new ArrayList<>(unique.values());
        sorted.sort(Comparator.comparingLong(RepositoryInfo::id));
        List<RepositoryInfo> cell = sorted.stream()
                .filter(repository -> repository.id() % inventory.cellCount() == inventory.cellIndex())
                .toList();
        int batchCount = (int) ((cell.size() + (long) inventory.batchSize() - 1) / inventory.batchSize());
        if (batchCount > 0 && inventory.batchIndex() >= batchCount) {
            throw new PolicyException("batch-index must be smaller than the selected cell batch count");
        }
        long from = (long) inventory.batchIndex() * inventory.batchSize();
        int start = (int) Math.min(from, cell.size());
        int end = (int) Math.min(from + inventory.batchSize(), cell.size());
        return new InventoryPartition(cell.subList(start, end), digest(sorted), sorted.size(),
                inventory.cellCount(), inventory.cellIndex(), cell.size(), inventory.batchSize(),
                inventory.batchIndex(), batchCount);
    }

    private static String digest(List<RepositoryInfo> sorted) {
        StringBuilder input = new StringBuilder();
        for (RepositoryInfo repository : sorted) {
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
