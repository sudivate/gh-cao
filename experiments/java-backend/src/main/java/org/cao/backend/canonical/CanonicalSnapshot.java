package org.cao.backend.canonical;

import com.fasterxml.jackson.core.JsonParser;
import com.fasterxml.jackson.core.JsonToken;
import com.fasterxml.jackson.core.StreamReadFeature;
import com.fasterxml.jackson.databind.DeserializationFeature;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.node.ObjectNode;
import java.io.BufferedInputStream;
import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.security.DigestInputStream;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.Collections;
import java.util.HexFormat;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.TreeMap;
import java.util.regex.Pattern;

/**
 * A verified canonical snapshot directory ({@code payload-hashes.json}, compacted
 * {@code gh-aw-logs-runs/} and {@code gh-aw-logs-records/} JSONL shards, {@code inventory-sources.json})
 * per {@code specs/server-ingestion.md} and {@code specs/dashboard-data.md} section 5.2.
 *
 * <p>{@link #verify} checks the manifest and every manifested shard hash before any row is read.
 * {@link #feed} then streams records, re-verifying each shard hash while reading, and rejects
 * rather than skips anything this backend does not implement: a registered collection without a
 * Java adapter, a non-empty inventory, or repository memory content.
 */
public final class CanonicalSnapshot {
    /** Bounds one JSONL line or JSON value, as {@code maxJSONRecordBytes} does in the Go server. */
    static final int MAX_LINE_BYTES = 16 << 20;

    private static final ObjectMapper JSON = new ObjectMapper()
        .enable(StreamReadFeature.STRICT_DUPLICATE_DETECTION.mappedFeature())
        .enable(DeserializationFeature.USE_BIG_DECIMAL_FOR_FLOATS);
    private static final Pattern SHA256 = Pattern.compile("[0-9a-fA-F]{64}");
    private static final String EMPTY_MEMORY_MANIFEST = "{\"version\":1,\"campaigns\":[]}";
    private static final Set<String> INVENTORY_COLLECTIONS =
        Set.of("campaigns", "repositories", "workflows");

    private final Path directory;
    private final Map<String, String> manifest;
    private final List<String> runShards;
    private final List<String> recordShards;
    private final String dataRevision;

    private CanonicalSnapshot(Path directory, Map<String, String> manifest, List<String> runShards,
        List<String> recordShards, String dataRevision) {
        this.directory = directory;
        this.manifest = manifest;
        this.runShards = runShards;
        this.recordShards = recordShards;
        this.dataRevision = dataRevision;
    }

    /** Identity of the verified content, equal to the Go server's {@code directoryRevision}. */
    public String dataRevision() {
        return dataRevision;
    }

    public List<String> runShards() {
        return runShards;
    }

    public List<String> recordShards() {
        return recordShards;
    }

    /** Verifies the manifest, every shard hash, the inventory and repository-memory absence. */
    public static CanonicalSnapshot verify(Path directory) {
        Path root;
        try {
            root = directory.toRealPath();
        } catch (IOException e) {
            throw new CanonicalException("snapshot directory is unavailable", e);
        }
        Map<String, String> manifest = readManifest(root);
        List<String> runs = new ArrayList<>();
        List<String> records = new ArrayList<>();
        for (String name : manifest.keySet()) {
            if (name.startsWith("gh-aw-logs-runs/") && name.endsWith(".jsonl")) {
                runs.add(name);
            } else if (name.startsWith("gh-aw-logs-records/") && name.endsWith(".jsonl")) {
                records.add(name);
            } else if (name.startsWith("gh-aw-logs-shards/")) {
                throw new CanonicalException(
                    "raw activity JSONL is not supported; compacted run/record shards are required");
            }
        }
        if (runs.isEmpty()) {
            throw new CanonicalException(
                "activity shard manifest is missing compacted run-information shards");
        }
        Collections.sort(runs);
        Collections.sort(records);
        for (List<String> phase : List.of(runs, records)) {
            for (String name : phase) {
                String actual = hashFile(shardPath(root, name));
                if (!actual.equalsIgnoreCase(manifest.get(name))) {
                    throw new CanonicalException("payload hash mismatch for " + name);
                }
            }
        }
        String inventoryHash = verifyInventory(root.resolve("inventory-sources.json"));
        requireNoRepositoryMemory(root);
        String memoryRevision = sha256Hex(EMPTY_MEMORY_MANIFEST.getBytes(StandardCharsets.UTF_8));
        return new CanonicalSnapshot(root, manifest, List.copyOf(runs), List.copyOf(records),
            directoryRevision(manifest, inventoryHash, memoryRevision));
    }

    /**
     * The Go server's {@code directoryRevision}: SHA-256 over the sorted manifest entries, the
     * inventory content hash and the repository-memory revision.
     */
    static String directoryRevision(Map<String, String> manifest, String inventoryHash,
        String memoryRevision) {
        MessageDigest digest = sha256();
        digest.update("canonical-session-types:1\0".getBytes(StandardCharsets.UTF_8));
        for (Map.Entry<String, String> e : new TreeMap<>(manifest).entrySet()) {
            digest.update((e.getKey() + "\0" + e.getValue().toLowerCase(java.util.Locale.ROOT) + "\0")
                .getBytes(StandardCharsets.UTF_8));
        }
        digest.update(("inventory\0" + inventoryHash).getBytes(StandardCharsets.UTF_8));
        digest.update(("\0additional\0" + memoryRevision).getBytes(StandardCharsets.UTF_8));
        return "sha256:" + HexFormat.of().formatHex(digest.digest());
    }

    /** Streams run-phase shards before record-phase shards into {@code sink}. */
    public void feed(RowSink sink) throws IOException {
        for (List<String> phase : List.of(runShards, recordShards)) {
            String kind = phase == runShards ? "runs" : "records";
            for (String name : phase) {
                readShard(sink, name, kind);
            }
        }
    }

    private static Map<String, String> readManifest(Path root) {
        Path file = root.resolve("payload-hashes.json");
        JsonNode node;
        try (InputStream in = Files.newInputStream(file)) {
            node = JSON.readTree(in);
        } catch (IOException e) {
            throw new CanonicalException("payload manifest is unreadable or invalid", e);
        }
        if (node == null || !node.isObject() || node.isEmpty()) {
            throw new CanonicalException("payload manifest must be a non-empty object");
        }
        Map<String, String> manifest = new TreeMap<>();
        node.fields().forEachRemaining(e -> {
            String name = e.getKey();
            if (!safeName(name)) {
                throw new CanonicalException("manifest path is unsafe");
            }
            if (!e.getValue().isTextual() || !SHA256.matcher(e.getValue().asText()).matches()) {
                throw new CanonicalException("manifest hash for " + name + " is not SHA-256");
            }
            manifest.put(name, e.getValue().asText());
        });
        return manifest;
    }

    /** A clean, relative, forward-slash path with no dot segments. */
    static boolean safeName(String name) {
        if (name.isEmpty() || name.startsWith("/") || name.contains("\\") || name.indexOf('\0') >= 0) {
            return false;
        }
        for (String segment : name.split("/", -1)) {
            if (segment.isEmpty() || segment.equals(".") || segment.equals("..")) {
                return false;
            }
        }
        return true;
    }

    /** Resolves a manifested shard and refuses a symlink or path that leaves the snapshot root. */
    private static Path shardPath(Path root, String name) {
        try {
            Path real = root.resolve(name).toRealPath();
            if (!real.startsWith(root) || !Files.isRegularFile(real)) {
                throw new CanonicalException("manifested payload " + name + " escapes the snapshot");
            }
            return real;
        } catch (IOException e) {
            throw new CanonicalException("read manifested payload " + name + ": unavailable", e);
        }
    }

    /**
     * Streams the inventory, hashing every byte. The Go server imports campaign, repository and
     * workflow inventory rows; this backend does not yet, so a non-empty inventory is rejected
     * instead of being silently ignored.
     */
    private static String verifyInventory(Path file) {
        MessageDigest digest = sha256();
        try (InputStream raw = Files.newInputStream(file);
             DigestInputStream in = new DigestInputStream(raw, digest);
             JsonParser parser = JSON.getFactory().createParser(in)) {
            if (parser.nextToken() != JsonToken.START_OBJECT) {
                throw new CanonicalException("inventory-sources.json must be an object");
            }
            while (parser.nextToken() == JsonToken.FIELD_NAME) {
                String name = parser.currentName();
                JsonToken value = parser.nextToken();
                if (INVENTORY_COLLECTIONS.contains(name)) {
                    requireEmptyInventory(parser, name, value);
                } else {
                    parser.skipChildren();
                }
            }
            if (parser.currentToken() != JsonToken.END_OBJECT || parser.nextToken() != null) {
                throw new CanonicalException("inventory contains trailing JSON");
            }
        } catch (IOException e) {
            throw new CanonicalException("read inventory-sources.json: unavailable or invalid", e);
        }
        return HexFormat.of().formatHex(digest.digest());
    }

    private static void requireEmptyInventory(JsonParser parser, String name, JsonToken value)
        throws IOException {
        boolean empty;
        if (value == JsonToken.START_ARRAY) {
            empty = parser.nextToken() == JsonToken.END_ARRAY;
            if (!empty) {
                parser.skipChildren();
            }
        } else if (value == JsonToken.START_OBJECT) {
            empty = true;
            while (parser.nextToken() == JsonToken.FIELD_NAME) {
                String field = parser.currentName();
                JsonToken inner = parser.nextToken();
                if (field.equals("rows")) {
                    empty = inner == JsonToken.START_ARRAY && parser.nextToken() == JsonToken.END_ARRAY;
                    if (!empty && inner == JsonToken.START_ARRAY) {
                        parser.skipChildren();
                    }
                } else {
                    parser.skipChildren();
                }
            }
        } else {
            throw new CanonicalException(
                "inventory input must be a row array or a logical-source envelope");
        }
        if (!empty) {
            throw new CanonicalException("inventory rows for " + name
                + " are not implemented by this backend");
        }
    }

    private static void requireNoRepositoryMemory(Path root) {
        if (Files.exists(root.resolve("memory/manifest.json"), java.nio.file.LinkOption.NOFOLLOW_LINKS)) {
            throw new CanonicalException("repository-memory content is not implemented by this backend");
        }
    }

    private void readShard(RowSink sink, String name, String kind) throws IOException {
        Path path = shardPath(directory, name);
        MessageDigest digest = sha256();
        long count = 0;
        Long expected = null;
        boolean header = false;
        try (InputStream raw = Files.newInputStream(path);
             InputStream in = new BufferedInputStream(new DigestInputStream(raw, digest))) {
            byte[] line;
            int number = 0;
            while ((line = nextLine(in)) != null) {
                number++;
                if (Thread.currentThread().isInterrupted()) {
                    throw new CanonicalException("ingestion cancelled");
                }
                if (new String(line, StandardCharsets.UTF_8).isBlank()) {
                    continue;
                }
                JsonNode envelope = parseLine(line, name, number);
                String type = text(envelope, "kind");
                if ("metadata".equals(type)) {
                    Long records = envelope.path("records").isIntegralNumber()
                        && envelope.path("records").canConvertToLong()
                        ? envelope.path("records").longValue() : null;
                    String phase = text(envelope, "phase");
                    if (header || count != 0 || records == null || records < 0
                        || !phase.isEmpty() && !phase.equals(kind)) {
                        throw new CanonicalException("normalized shard metadata is invalid");
                    }
                    header = true;
                    expected = records;
                } else if ("record".equals(type)) {
                    if (!header) {
                        throw new CanonicalException(
                            "normalized shard requires its metadata header before records");
                    }
                    appendRecord(sink, envelope, kind, name, number);
                    count++;
                } else {
                    throw new CanonicalException(name + ":" + number
                        + " has unsupported canonical envelope");
                }
            }
        }
        if (!HexFormat.of().formatHex(digest.digest()).equalsIgnoreCase(manifest.get(name))) {
            throw new CanonicalException("payload hash mismatch while ingesting " + name);
        }
        if (expected == null || expected != count) {
            throw new CanonicalException("normalized shard record count does not match its metadata");
        }
    }

    private static void appendRecord(RowSink sink, JsonNode envelope, String kind, String name,
        int number) {
        String collection = text(envelope, "collection");
        if (!CanonicalColumns.REGISTERED.contains(collection)) {
            throw new CanonicalException("normalized shard collection is not registered by TypeSpec");
        }
        if (CanonicalColumns.RUN_PHASE.contains(collection) != "runs".equals(kind)) {
            throw new CanonicalException("normalized collection is in the wrong shard phase");
        }
        if (!CanonicalColumns.implemented(collection)) {
            throw new CanonicalException("collection " + collection
                + " is registered but not implemented by this backend");
        }
        JsonNode record = envelope.get("record");
        if (record == null || !record.isObject()) {
            throw new CanonicalException(name + ":" + number + " record must be an object");
        }
        sink.append(collection, (ObjectNode) record);
    }

    private static JsonNode parseLine(byte[] line, String name, int number) {
        try {
            JsonNode node = JSON.readTree(line);
            if (node == null || !node.isObject()) {
                throw new CanonicalException(name + ":" + number + " must contain valid canonical JSON");
            }
            return node;
        } catch (IOException e) {
            throw new CanonicalException(name + ":" + number + " must contain valid canonical JSON");
        }
    }

    private static String text(JsonNode node, String field) {
        JsonNode value = node.get(field);
        return value != null && value.isTextual() ? value.asText() : "";
    }

    /** Reads one line without exceeding {@link #MAX_LINE_BYTES}; null at end of input. */
    static byte[] nextLine(InputStream in) throws IOException {
        ByteArrayOutputStream line = new ByteArrayOutputStream();
        int b;
        boolean any = false;
        while ((b = in.read()) >= 0) {
            any = true;
            if (b == '\n') {
                return line.toByteArray();
            }
            if (line.size() >= MAX_LINE_BYTES) {
                throw new CanonicalException("canonical JSON line exceeds the bounded record budget");
            }
            line.write(b);
        }
        return any ? line.toByteArray() : null;
    }

    private static String hashFile(Path path) {
        MessageDigest digest = sha256();
        try (InputStream in = new DigestInputStream(Files.newInputStream(path), digest)) {
            in.readAllBytes();
        } catch (IOException e) {
            throw new CanonicalException("read manifested payload: unavailable", e);
        }
        return HexFormat.of().formatHex(digest.digest());
    }

    private static String sha256Hex(byte[] bytes) {
        return HexFormat.of().formatHex(sha256().digest(bytes));
    }

    private static MessageDigest sha256() {
        try {
            return MessageDigest.getInstance("SHA-256");
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }

    /** Receives each verified record in shard order; implementations reject what they cannot store. */
    public interface RowSink {
        void append(String collection, ObjectNode record);
    }
}
