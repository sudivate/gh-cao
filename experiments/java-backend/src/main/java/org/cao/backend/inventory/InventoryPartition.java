package org.cao.backend.inventory;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HexFormat;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import org.cao.backend.policy.ControlPolicy;
import org.cao.backend.policy.PolicyException;

/**
 * Deterministic inventory cell/batch partitioning (specs/control-architecture.md §5.3: "Inventory
 * partitioning MUST be deterministic for the same inventory and effective values").
 *
 * <p>Repositories are de-duplicated by id (last occurrence wins), ordered by id, versioned by a SHA-256
 * digest over their canonical JSON lines, reduced to the cell {@code id % cellCount == cellIndex} and
 * sliced into the selected batch.
 */
public final class InventoryPartition {

    /** Result of one partition selection. */
    public record Selection(
            String version,
            int inventoryCount,
            int cellCount,
            int cellIndex,
            int cellRepositoryCount,
            int batchSize,
            int batchIndex,
            int batchCount,
            List<Repository> candidates) {

        public String batchId() {
            return version + ":cell-" + cellIndex + "-of-" + cellCount + ":batch-" + batchIndex + "-of-" + batchCount;
        }
    }

    private InventoryPartition() { }

    public static Selection select(List<Repository> repositories, ControlPolicy.Inventory configuration) {
        Map<Long, Repository> unique = new LinkedHashMap<>();
        for (Repository repository : repositories) {
            unique.put(repository.id(), repository);
        }
        List<Repository> sorted = new ArrayList<>(unique.values());
        sorted.sort(Comparator.comparingLong(Repository::id).thenComparing(Repository::fullName));
        List<Repository> cell = sorted.stream()
                .filter(repository -> repository.id() % configuration.cellCount() == configuration.cellIndex())
                .toList();
        int batchCount = (int) ((cell.size() + (long) configuration.batchSize() - 1) / configuration.batchSize());
        if (batchCount > 0 && configuration.batchIndex() >= batchCount) {
            throw new PolicyException("batch-index must be smaller than the selected cell batch count (" + batchCount + ")");
        }
        long from = (long) configuration.batchIndex() * configuration.batchSize();
        int start = (int) Math.min(from, cell.size());
        int end = (int) Math.min(from + configuration.batchSize(), cell.size());
        return new Selection(version(sorted), sorted.size(), configuration.cellCount(), configuration.cellIndex(),
                cell.size(), configuration.batchSize(), configuration.batchIndex(), batchCount,
                List.copyOf(cell.subList(start, end)));
    }

    /** {@code sha256:<hex>} over one canonical JSON line per repository sorted by id. */
    static String version(List<Repository> sorted) {
        StringBuilder input = new StringBuilder();
        for (Repository repository : sorted) {
            input.append(canonicalJson(repository)).append('\n');
        }
        try {
            byte[] digest = MessageDigest.getInstance("SHA-256")
                    .digest(input.toString().getBytes(StandardCharsets.UTF_8));
            return "sha256:" + HexFormat.of().formatHex(digest);
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }

    /** Compact JSON with the fixed key order of the CAO inventory record; absent strings render as null. */
    static String canonicalJson(Repository repository) {
        return "{\"id\":" + repository.id()
                + ",\"full_name\":" + string(repository.fullName())
                + ",\"archived\":" + repository.archived()
                + ",\"disabled\":" + repository.disabled()
                + ",\"private\":" + repository.isPrivate()
                + ",\"pushed_at\":" + string(repository.pushedAt())
                + ",\"default_branch\":" + string(repository.defaultBranch()) + "}";
    }

    private static String string(String value) {
        if (value == null) {
            return "null";
        }
        StringBuilder out = new StringBuilder("\"");
        for (int index = 0; index < value.length(); index++) {
            char c = value.charAt(index);
            switch (c) {
                case '"' -> out.append("\\\"");
                case '\\' -> out.append("\\\\");
                case '\b' -> out.append("\\b");
                case '\f' -> out.append("\\f");
                case '\n' -> out.append("\\n");
                case '\r' -> out.append("\\r");
                case '\t' -> out.append("\\t");
                default -> {
                    boolean loneSurrogate = Character.isHighSurrogate(c)
                            ? index + 1 >= value.length() || !Character.isLowSurrogate(value.charAt(index + 1))
                            : Character.isLowSurrogate(c) && (index == 0 || !Character.isHighSurrogate(value.charAt(index - 1)));
                    if (c < 0x20 || loneSurrogate) {
                        out.append(String.format("\\u%04x", (int) c));
                    } else {
                        out.append(c);
                    }
                }
            }
        }
        return out.append('"').toString();
    }
}
