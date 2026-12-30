package org.cao.backend.canonical;

import com.fasterxml.jackson.core.JsonParser;
import com.fasterxml.jackson.databind.DeserializationFeature;
import com.fasterxml.jackson.databind.JsonNode;
import com.fasterxml.jackson.databind.ObjectMapper;
import java.io.BufferedInputStream;
import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.LinkOption;
import java.nio.file.Path;
import java.security.MessageDigest;
import java.security.NoSuchAlgorithmException;
import java.util.ArrayList;
import java.util.HexFormat;
import java.util.Iterator;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.TreeMap;
import java.util.regex.Pattern;

/**
 * Reads and verifies a canonical snapshot directory per {@code specs/dashboard-data.md} section 5.2
 * and section 36: {@code payload-hashes.json} must hash-verify every manifested compacted shard
 * before anything is read as canonical data. Nothing is returned for an unverifiable snapshot.
 */
public final class CanonicalSnapshot {
    /** Canonical schema version of the embedded normalizer (specs/dashboard-data.md section 5.2). */
    public static final int SCHEMA_VERSION = 39;
    static final int MAX_MANIFEST_BYTES = 4 * 1024 * 1024;
    static final int MAX_LINE_BYTES = 16 * 1024 * 1024;
    static final long MAX_ROWS = 1_000_000;
    private static final String RUNS_DIRECTORY = "gh-aw-logs-runs/";
    private static final String RECORDS_DIRECTORY = "gh-aw-logs-records/";
    private static final Pattern SHA256 = Pattern.compile("^[0-9a-fA-F]{64}$");
    private static final ObjectMapper JSON = new ObjectMapper()
        .enable(JsonParser.Feature.STRICT_DUPLICATE_DETECTION)
        .enable(DeserializationFeature.FAIL_ON_TRAILING_TOKENS);

    /** One verified, decoded row with its collection. */
    public record Row(CanonicalCollection collection, CanonicalCollection.Bound bound) { }

    private final String dataRevision;
    private final List<Row> rows;

    private CanonicalSnapshot(String dataRevision, List<Row> rows) {
        this.dataRevision = dataRevision;
        this.rows = rows;
    }

    /** {@code sha256:} digest over the sorted manifest entries; identical content yields an identical revision. */
    public String dataRevision() {
        return dataRevision;
    }

    /** Rows in publication order: run-phase shards first, then record shards. */
    public List<Row> rows() {
        return rows;
    }

    /** Verifies the manifest and every shard, then decodes them; any failure rejects the whole snapshot. */
    public static CanonicalSnapshot read(Path directory) {
        Map<String, String> manifest = manifest(directory);
        List<String> runs = new ArrayList<>();
        List<String> records = new ArrayList<>();
        for (Map.Entry<String, String> entry : manifest.entrySet()) {
            String name = entry.getKey();
            if (name.startsWith("gh-aw-logs-shards/")) {
                throw new CanonicalInputException(
                    "raw activity JSONL is not supported; compacted run/record shards are required");
            } else if (name.startsWith(RUNS_DIRECTORY) && name.endsWith(".jsonl")) {
                runs.add(name);
            } else if (name.startsWith(RECORDS_DIRECTORY) && name.endsWith(".jsonl")) {
                records.add(name);
            }
        }
        if (runs.isEmpty()) {
            throw new CanonicalInputException(
                "activity shard manifest is missing compacted run-information shards");
        }
        List<Row> rows = new ArrayList<>();
        // Run-owned identity always precedes linked records, matching the Go ingestion order.
        for (List<String> phase : List.of(runs, records)) {
            for (String name : phase) {
                shard(directory, name, manifest.get(name), phase == runs, rows);
            }
        }
        return new CanonicalSnapshot(revision(manifest), List.copyOf(rows));
    }

    private static Map<String, String> manifest(Path directory) {
        byte[] content = readBounded(directory.resolve("payload-hashes.json"), MAX_MANIFEST_BYTES,
            "payload manifest");
        JsonNode root;
        try {
            root = JSON.readTree(content);
        } catch (IOException e) {
            throw new CanonicalInputException("payload manifest is not valid JSON without duplicate keys");
        }
        if (root == null || !root.isObject() || root.isEmpty()) {
            throw new CanonicalInputException("payload manifest must be a nonempty object");
        }
        Map<String, String> manifest = new TreeMap<>();
        Iterator<Map.Entry<String, JsonNode>> fields = root.fields();
        while (fields.hasNext()) {
            Map.Entry<String, JsonNode> field = fields.next();
            String name = field.getKey();
            if (!safeName(name)) {
                throw new CanonicalInputException("manifest path is unsafe: " + printable(name));
            }
            JsonNode hash = field.getValue();
            if (!hash.isTextual() || !SHA256.matcher(hash.textValue()).matches()) {
                throw new CanonicalInputException("manifest hash for " + printable(name)
                    + " is not SHA-256");
            }
            manifest.put(name, hash.textValue().toLowerCase(Locale.ROOT));
        }
        return manifest;
    }

    /** Relative, forward-slash, normalized names only: no absolute paths, dot segments or backslashes. */
    static boolean safeName(String name) {
        if (name.isEmpty() || name.startsWith("/") || name.indexOf('\\') >= 0 || name.indexOf('\0') >= 0
            || name.length() > 512) {
            return false;
        }
        for (String segment : name.split("/", -1)) {
            if (segment.isEmpty() || segment.equals(".") || segment.equals("..")) {
                return false;
            }
        }
        return true;
    }

    private static void shard(Path directory, String name, String expected, boolean runPhase, List<Row> out) {
        Path path = directory.resolve(name).normalize();
        if (!path.startsWith(directory.normalize()) || Files.isSymbolicLink(path)
            || !Files.isRegularFile(path, LinkOption.NOFOLLOW_LINKS)) {
            throw new CanonicalInputException("manifested payload is missing or not a regular file: "
                + printable(name));
        }
        MessageDigest digest = sha256();
        List<Row> decoded = new ArrayList<>();
        long expectedRecords = -1;
        long count = 0;
        try (InputStream in = new BufferedInputStream(Files.newInputStream(path))) {
            ByteArrayOutputStream line = new ByteArrayOutputStream();
            int b;
            int lineNumber = 1;
            boolean header = false;
            while (true) {
                b = in.read();
                if (b >= 0) {
                    digest.update((byte) b);
                }
                if (b == '\n' || b < 0) {
                    if (line.size() > 0 && !blank(line.toByteArray())) {
                        JsonNode envelope = parse(line.toByteArray(), name, lineNumber);
                        String kind = envelope.path("kind").asText("");
                        if ("metadata".equals(kind)) {
                            expectedRecords = metadata(envelope, header, count, runPhase);
                            header = true;
                        } else if ("record".equals(kind) && header) {
                            if (++count > MAX_ROWS) {
                                throw new CanonicalInputException("shard exceeds the row bound: " + name);
                            }
                            decoded.add(record(envelope, runPhase, name, lineNumber));
                        } else {
                            throw new CanonicalInputException(name + ":" + lineNumber
                                + " has unsupported canonical envelope or missing metadata header");
                        }
                    }
                    line.reset();
                    lineNumber++;
                    if (b < 0) {
                        break;
                    }
                } else {
                    if (line.size() >= MAX_LINE_BYTES) {
                        throw new CanonicalInputException(name + ":" + lineNumber + " exceeds the line bound");
                    }
                    line.write(b);
                }
            }
        } catch (IOException e) {
            throw new CanonicalInputException("cannot read manifested payload: " + printable(name), e);
        }
        if (!HexFormat.of().formatHex(digest.digest()).equals(expected)) {
            throw new CanonicalInputException("payload hash mismatch for " + printable(name));
        }
        if (expectedRecords < 0 || expectedRecords != count) {
            throw new CanonicalInputException("normalized shard record count does not match its metadata: "
                + printable(name));
        }
        out.addAll(decoded);
    }

    private static long metadata(JsonNode envelope, boolean header, long count, boolean runPhase) {
        JsonNode records = envelope.get("records");
        JsonNode phase = envelope.get("phase");
        JsonNode schema = envelope.get("schemaVersion");
        if (header || count != 0 || records == null || !records.isIntegralNumber()
            || !records.canConvertToLong() || records.longValue() < 0
            || phase != null && !phase.isTextual()
            || phase != null && !phase.textValue().isEmpty()
                && !phase.textValue().equals(runPhase ? "runs" : "records")) {
            throw new CanonicalInputException("normalized shard metadata is invalid");
        }
        if (schema == null || !schema.isIntegralNumber() || schema.intValue() != SCHEMA_VERSION) {
            throw new CanonicalInputException("unsupported canonical schemaVersion; the Java backend reads "
                + SCHEMA_VERSION + " only and never relabels rows");
        }
        return records.longValue();
    }

    private static Row record(JsonNode envelope, boolean runPhase, String name, int line) {
        JsonNode collectionName = envelope.get("collection");
        CanonicalCollection collection = CanonicalCollection.of(
            collectionName != null && collectionName.isTextual() ? collectionName.textValue() : null);
        // Repositories, workflows and runs are all run-phase collections in Go's shard contract.
        if (!runPhase) {
            throw new CanonicalInputException("normalized collection is in the wrong shard phase");
        }
        try {
            return new Row(collection, collection.bind(envelope.get("record")));
        } catch (CanonicalInputException e) {
            throw new CanonicalInputException(name + ":" + line + ": " + e.getMessage(), e);
        }
    }

    private static JsonNode parse(byte[] bytes, String name, int line) {
        try {
            JsonNode node = JSON.readTree(bytes);
            if (node == null || !node.isObject()) {
                throw new CanonicalInputException(name + ":" + line + " must contain a JSON object");
            }
            return node;
        } catch (IOException e) {
            throw new CanonicalInputException(name + ":" + line + " must contain valid canonical JSON");
        }
    }

    private static boolean blank(byte[] bytes) {
        for (byte b : bytes) {
            if (b != ' ' && b != '\t' && b != '\r') {
                return false;
            }
        }
        return true;
    }

    private static String revision(Map<String, String> manifest) {
        MessageDigest digest = sha256();
        digest.update("canonical-java-subset:1\0".getBytes(StandardCharsets.UTF_8));
        for (Map.Entry<String, String> entry : manifest.entrySet()) {
            digest.update((entry.getKey() + "\0" + entry.getValue() + "\0").getBytes(StandardCharsets.UTF_8));
        }
        return "sha256:" + HexFormat.of().formatHex(digest.digest());
    }

    private static byte[] readBounded(Path file, int limit, String what) {
        if (Files.isSymbolicLink(file) || !Files.isRegularFile(file, LinkOption.NOFOLLOW_LINKS)) {
            throw new CanonicalInputException(what + " is missing or not a regular file");
        }
        try (InputStream in = Files.newInputStream(file)) {
            byte[] content = in.readNBytes(limit + 1);
            if (content.length > limit) {
                throw new CanonicalInputException(what + " exceeds " + limit + " bytes");
            }
            return content;
        } catch (IOException e) {
            throw new CanonicalInputException("cannot read " + what, e);
        }
    }

    private static MessageDigest sha256() {
        try {
            return MessageDigest.getInstance("SHA-256");
        } catch (NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }

    private static String printable(String value) {
        String cut = value.length() > 80 ? value.substring(0, 80) : value;
        return cut.replaceAll("[\\p{Cntrl}]", "?");
    }
}
