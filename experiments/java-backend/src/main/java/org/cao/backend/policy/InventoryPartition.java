package org.cao.backend.policy;

import java.nio.charset.StandardCharsets;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.Comparator;
import java.util.HexFormat;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.TreeMap;

/**
 * Deterministic cell and batch partitioning of bounded inventory evidence (specs/control-architecture.md
 * §5.3: "Inventory partitioning MUST be deterministic for the same inventory and effective values").
 * The inventory version digest is byte-compatible with {@code inventoryDigest} in
 * {@code .github/workflows/shared/control.mjs}, which hashes {@code JSON.stringify} lines.
 */
public final class InventoryPartition {
    private static final long MAX_SAFE_ID = 9_007_199_254_740_991L;

    private InventoryPartition() { }

    /** Partition result; {@code candidates} is the selected batch of the selected cell. */
    public record Result(
            List<RepositoryInfo> candidates,
            String version,
            int inventoryRepositoryCount,
            int cellRepositoryCount,
            int batchCount,
            String batchId) { }

    /**
     * @param targetShortcut a single requested target bypasses cell selection, as in the JS resolver
     */
    public static Result select(List<RepositoryInfo> repositories, ControlPolicy.Inventory inventory,
            boolean targetShortcut) {
        Map<Long, RepositoryInfo> unique = new TreeMap<>();
        for (RepositoryInfo repository : repositories) {
            if (repository.id() > MAX_SAFE_ID) {
                throw new PolicyException("repository id exceeds the safe integer range");
            }
            unique.put(repository.id(), repository);
        }
        List<RepositoryInfo> sorted = new ArrayList<>(unique.values());
        sorted.sort(Comparator.comparingLong(RepositoryInfo::id));
        String version = digest(sorted);
        List<RepositoryInfo> cell = targetShortcut ? sorted : sorted.stream()
                .filter(repository -> repository.id() % inventory.cellCount() == inventory.cellIndex())
                .toList();
        int batchCount = (cell.size() + inventory.batchSize() - 1) / inventory.batchSize();
        if (batchCount > 0 && inventory.batchIndex() >= batchCount) {
            throw new PolicyException(
                    "batch_index must be smaller than the selected cell batch count (" + batchCount + ")");
        }
        long from = (long) inventory.batchIndex() * inventory.batchSize();
        int start = (int) Math.min(from, cell.size());
        int end = (int) Math.min(from + inventory.batchSize(), cell.size());
        String batchId = version + ":cell-" + inventory.cellIndex() + "-of-" + inventory.cellCount()
                + ":batch-" + inventory.batchIndex() + "-of-" + batchCount;
        return new Result(List.copyOf(cell.subList(start, end)), version, sorted.size(), cell.size(),
                batchCount, batchId);
    }

    static String digest(List<RepositoryInfo> sorted) {
        StringBuilder input = new StringBuilder();
        for (RepositoryInfo repository : sorted) {
            input.append(stringify(repository)).append('\n');
        }
        try {
            byte[] hash = MessageDigest.getInstance("SHA-256")
                    .digest(input.toString().getBytes(StandardCharsets.UTF_8));
            return "sha256:" + HexFormat.of().formatHex(hash);
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }

    /** Equivalent of {@code JSON.stringify({id, full_name, archived, disabled, private, pushed_at, default_branch})}. */
    static String stringify(RepositoryInfo repository) {
        StringBuilder out = new StringBuilder("{\"id\":").append(repository.id());
        out.append(",\"full_name\":");
        quote(out, repository.fullName());
        out.append(",\"archived\":").append(repository.archived());
        out.append(",\"disabled\":").append(repository.disabled());
        out.append(",\"private\":").append(repository.isPrivate());
        out.append(",\"pushed_at\":");
        quote(out, repository.pushedAt());
        out.append(",\"default_branch\":");
        quote(out, repository.defaultBranch());
        return out.append('}').toString();
    }

    private static void quote(StringBuilder out, String value) {
        if (value == null) {
            out.append("null");
            return;
        }
        out.append('"');
        for (int i = 0; i < value.length(); i++) {
            char c = value.charAt(i);
            switch (c) {
                case '"' -> out.append("\\\"");
                case '\\' -> out.append("\\\\");
                case '\b' -> out.append("\\b");
                case '\f' -> out.append("\\f");
                case '\n' -> out.append("\\n");
                case '\r' -> out.append("\\r");
                case '\t' -> out.append("\\t");
                default -> {
                    boolean lone = Character.isHighSurrogate(c)
                            ? i + 1 >= value.length() || !Character.isLowSurrogate(value.charAt(i + 1))
                            : Character.isLowSurrogate(c) && (i == 0 || !Character.isHighSurrogate(value.charAt(i - 1)));
                    if (c < 0x20 || lone) {
                        out.append(String.format(Locale.ROOT, "\\u%04x", (int) c));
                    } else {
                        out.append(c);
                    }
                }
            }
        }
        out.append('"');
    }
}
