package org.cao.backend.policy;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HexFormat;
import java.util.List;
import java.util.Map;
import java.util.TreeMap;

/**
 * Deterministic inventory partitioning (specs/control-architecture.md §5.3): the same inventory and
 * effective values always select the same cell and batch. Repositories are deduplicated by id, ordered
 * by id, assigned to the cell {@code id % cellCount} and sliced into fixed-size batches.
 */
public record InventoryPartition(
        String inventoryVersion,
        int inventoryRepositoryCount,
        int cellCount,
        int cellIndex,
        int cellRepositoryCount,
        int batchSize,
        int batchIndex,
        int batchCount,
        String batchId,
        List<RepositoryRecord> candidates) {

    public static InventoryPartition of(List<RepositoryRecord> repositories, ControlPolicy.Inventory limits) {
        Map<Long, RepositoryRecord> unique = new TreeMap<>();
        for (RepositoryRecord repository : repositories) {
            RepositoryRecord previous = unique.putIfAbsent(repository.id(), repository);
            if (previous != null && !previous.equals(repository)) {
                throw new PolicyException("inventory contains conflicting records for one repository id");
            }
        }
        if (unique.size() > limits.maxScanRepositories()) {
            throw new PolicyException("inventory exceeds max-scan-repositories");
        }
        List<RepositoryRecord> sorted = new ArrayList<>(unique.values());
        sorted.sort(Comparator.comparingLong(RepositoryRecord::id));
        String version = version(sorted);
        List<RepositoryRecord> cell = sorted.stream()
                .filter(repository -> repository.id() % limits.cellCount() == limits.cellIndex()).toList();
        int batchCount = (cell.size() + limits.batchSize() - 1) / limits.batchSize();
        if (batchCount > 0 && limits.batchIndex() >= batchCount) {
            throw new PolicyException(
                    "batch-index must be smaller than the selected cell batch count (" + batchCount + ")");
        }
        int from = (int) Math.min((long) limits.batchIndex() * limits.batchSize(), cell.size());
        int to = (int) Math.min((long) from + limits.batchSize(), cell.size());
        String batchId = version + ":cell-" + limits.cellIndex() + "-of-" + limits.cellCount()
                + ":batch-" + limits.batchIndex() + "-of-" + batchCount;
        return new InventoryPartition(version, sorted.size(), limits.cellCount(), limits.cellIndex(), cell.size(),
                limits.batchSize(), limits.batchIndex(), batchCount, batchId, List.copyOf(cell.subList(from, to)));
    }

    private static String version(List<RepositoryRecord> sorted) {
        StringBuilder input = new StringBuilder();
        for (RepositoryRecord repository : sorted) {
            input.append(repository.canonicalJson()).append('\n');
        }
        try {
            byte[] digest = MessageDigest.getInstance("SHA-256")
                    .digest(input.toString().getBytes(StandardCharsets.UTF_8));
            return "sha256:" + HexFormat.of().formatHex(digest);
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }
}
