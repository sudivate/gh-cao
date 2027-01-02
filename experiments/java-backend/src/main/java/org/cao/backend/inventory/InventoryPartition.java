package org.cao.backend.inventory;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.Comparator;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

/**
 * Deterministic inventory version, cell and batch selection, compatible with the JavaScript
 * {@code createInventory}/{@code inventoryDigest} in {@code .github/workflows/shared/control.mjs}.
 *
 * @param version {@code sha256:} digest of the unique, id-sorted inventory
 */
public record InventoryPartition(
        String version,
        int repositoryCount,
        int cellCount,
        int cellIndex,
        int cellRepositoryCount,
        int batchSize,
        int batchIndex,
        int batchCount,
        String batchId,
        List<RepositoryMetadata> candidates) {

    /**
     * @param singleTarget an explicit target_repo bypasses cell selection, as in the JavaScript resolver
     */
    public static InventoryPartition of(List<RepositoryMetadata> repositories, int cellCount, int cellIndex,
            int batchSize, int batchIndex, boolean singleTarget) {
        if (cellCount < 1 || cellIndex < 0 || cellIndex >= cellCount || batchSize < 1 || batchIndex < 0) {
            throw new InventoryUnavailableException("invalid inventory partition bounds");
        }
        Map<Long, RepositoryMetadata> unique = new HashMap<>();
        for (RepositoryMetadata repository : repositories) {
            unique.put(repository.id(), repository);
        }
        List<RepositoryMetadata> sorted = unique.values().stream()
                .sorted(Comparator.comparingLong(RepositoryMetadata::id)).toList();
        String version = digest(sorted);
        List<RepositoryMetadata> cell = singleTarget ? sorted
                : sorted.stream().filter(r -> r.id() % cellCount == cellIndex).toList();
        int batchCount = (int) Math.ceil(cell.size() / (double) batchSize);
        if (batchCount > 0 && batchIndex >= batchCount) {
            throw new InventoryUnavailableException(
                    "batch_index must be smaller than the selected cell batch count (" + batchCount + ")");
        }
        int from = (int) Math.min((long) batchIndex * batchSize, cell.size());
        int to = (int) Math.min((long) (batchIndex + 1) * batchSize, cell.size());
        return new InventoryPartition(version, sorted.size(), cellCount, cellIndex, cell.size(), batchSize,
                batchIndex, batchCount,
                version + ":cell-" + cellIndex + "-of-" + cellCount + ":batch-" + batchIndex + "-of-" + batchCount,
                List.copyOf(cell.subList(from, to)));
    }

    /** SHA-256 over {@code JSON.stringify(repository)} lines of the id-sorted inventory. */
    public static String digest(List<RepositoryMetadata> sorted) {
        StringBuilder input = new StringBuilder();
        for (RepositoryMetadata repository : sorted) {
            input.append(JsJson.repository(repository)).append('\n');
        }
        try {
            byte[] hash = MessageDigest.getInstance("SHA-256").digest(input.toString().getBytes(StandardCharsets.UTF_8));
            StringBuilder hex = new StringBuilder("sha256:");
            for (byte b : hash) {
                hex.append(Character.forDigit((b >> 4) & 0xf, 16)).append(Character.forDigit(b & 0xf, 16));
            }
            return hex.toString();
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }
}
