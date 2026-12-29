package org.cao.backend.inventory;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HashSet;
import java.util.HexFormat;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.Set;

/**
 * Deterministic inventory versioning and cell/batch partitioning
 * (specs/control-architecture.md §5.3 "Inventory partitioning MUST be deterministic").
 */
public final class InventoryPartition {
    private InventoryPartition() { }

    /** Result of {@link #select}; {@code candidates} is the requested batch of the requested cell. */
    public record Selection(
            String inventoryVersion,
            int inventoryRepositoryCount,
            int cellCount,
            int cellIndex,
            int cellRepositoryCount,
            int batchSize,
            int batchIndex,
            int batchCount,
            String batchId,
            List<RepositoryMetadata> candidates) { }

    public static Selection select(List<RepositoryMetadata> repositories, int cellCount, int cellIndex,
            int batchSize, int batchIndex) {
        if (cellCount < 1 || cellCount > 1000 || cellIndex < 0 || cellIndex >= cellCount) {
            throw new IllegalArgumentException("cell index must be smaller than the cell count (1..1000)");
        }
        if (batchSize < 1 || batchSize > 100_000 || batchIndex < 0) {
            throw new IllegalArgumentException("batch size must be 1..100000 and batch index non-negative");
        }
        List<RepositoryMetadata> sorted = unique(repositories);
        String version = version(sorted);
        List<RepositoryMetadata> cell = new ArrayList<>();
        for (RepositoryMetadata repository : sorted) {
            if (repository.id() % cellCount == cellIndex) {
                cell.add(repository);
            }
        }
        int batchCount = (int) ((cell.size() + (long) batchSize - 1) / batchSize);
        if (batchCount > 0 && batchIndex >= batchCount) {
            throw new IllegalArgumentException(
                    "batch index must be smaller than the selected cell batch count (" + batchCount + ")");
        }
        int from = (int) Math.min((long) batchIndex * batchSize, cell.size());
        int to = (int) Math.min((long) (batchIndex + 1) * batchSize, cell.size());
        String batchId = version + ":cell-" + cellIndex + "-of-" + cellCount + ":batch-" + batchIndex + "-of-" + batchCount;
        return new Selection(version, sorted.size(), cellCount, cellIndex, cell.size(), batchSize, batchIndex,
                batchCount, batchId, List.copyOf(cell.subList(from, to)));
    }

    /** Sorted by id; duplicate ids collapse (last wins) but one name under two ids is malformed evidence. */
    static List<RepositoryMetadata> unique(List<RepositoryMetadata> repositories) {
        Map<Long, RepositoryMetadata> byId = new LinkedHashMap<>();
        for (RepositoryMetadata repository : repositories) {
            byId.put(repository.id(), repository);
        }
        Set<String> names = new HashSet<>();
        for (RepositoryMetadata repository : byId.values()) {
            if (!names.add(repository.fullName().toLowerCase(Locale.ROOT))) {
                throw new InventoryUnavailableException("inventory-response-invalid",
                        "one repository name appears under more than one identity");
            }
        }
        List<RepositoryMetadata> sorted = new ArrayList<>(byId.values());
        sorted.sort(Comparator.comparingLong(RepositoryMetadata::id));
        return sorted;
    }

    /** {@code sha256:} over one canonical JSON object per line, identical to the shared control resolver. */
    static String version(List<RepositoryMetadata> sorted) {
        StringBuilder input = new StringBuilder();
        for (RepositoryMetadata repository : sorted) {
            input.append("{\"id\":").append(repository.id())
                    .append(",\"full_name\":").append(quote(repository.fullName()))
                    .append(",\"archived\":").append(repository.archived())
                    .append(",\"disabled\":").append(repository.disabled())
                    .append(",\"private\":").append(repository.isPrivate())
                    .append(",\"pushed_at\":").append(quote(repository.pushedAt()))
                    .append(",\"default_branch\":").append(quote(repository.defaultBranch()))
                    .append("}\n");
        }
        try {
            byte[] digest = MessageDigest.getInstance("SHA-256")
                    .digest(input.toString().getBytes(StandardCharsets.UTF_8));
            return "sha256:" + HexFormat.of().formatHex(digest);
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }

    /** ECMAScript JSON.stringify string escaping; metadata never contains lone surrogates. */
    private static String quote(String value) {
        if (value == null) {
            return "null";
        }
        StringBuilder out = new StringBuilder("\"");
        for (int index = 0; index < value.length(); index++) {
            char current = value.charAt(index);
            switch (current) {
                case '"' -> out.append("\\\"");
                case '\\' -> out.append("\\\\");
                case '\b' -> out.append("\\b");
                case '\f' -> out.append("\\f");
                case '\n' -> out.append("\\n");
                case '\r' -> out.append("\\r");
                case '\t' -> out.append("\\t");
                default -> {
                    if (current < 0x20) {
                        out.append(String.format("\\u%04x", (int) current));
                    } else {
                        out.append(current);
                    }
                }
            }
        }
        return out.append('"').toString();
    }
}
