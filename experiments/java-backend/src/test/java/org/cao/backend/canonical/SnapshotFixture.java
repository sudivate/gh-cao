package org.cao.backend.canonical;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.security.MessageDigest;
import java.util.HexFormat;
import java.util.LinkedHashMap;
import java.util.Map;

/** Builds synthetic, hash-consistent snapshot directories; no operational data is involved. */
final class SnapshotFixture {
    static final String RUNS = "gh-aw-logs-runs/a.jsonl";
    static final String RECORDS = "gh-aw-logs-records/a.jsonl";

    private final Path root;
    private final Map<String, byte[]> files = new LinkedHashMap<>();

    SnapshotFixture(Path root) {
        this.root = root;
        file("inventory-sources.json", "{}");
    }

    SnapshotFixture file(String name, String content) {
        files.put(name, content.getBytes(StandardCharsets.UTF_8));
        return this;
    }

    SnapshotFixture runShard(String... records) {
        return file(RUNS, shard("runs", records));
    }

    SnapshotFixture recordShard(String... records) {
        return file(RECORDS, shard("records", records));
    }

    static String shard(String phase, String... records) {
        StringBuilder out = new StringBuilder("{\"kind\":\"metadata\",\"phase\":\"" + phase
            + "\",\"records\":" + records.length + ",\"schemaVersion\":37}\n");
        for (String record : records) {
            out.append(record).append('\n');
        }
        return out.toString();
    }

    static String record(String collection, String json) {
        return "{\"kind\":\"record\",\"collection\":\"" + collection + "\",\"record\":" + json + "}";
    }

    /** Writes every file and a manifest hashing exactly the shard files. */
    Path write() throws IOException {
        StringBuilder manifest = new StringBuilder("{");
        for (Map.Entry<String, byte[]> e : files.entrySet()) {
            Path path = root.resolve(e.getKey());
            Files.createDirectories(path.getParent());
            Files.write(path, e.getValue());
            if (e.getKey().startsWith("gh-aw-logs-")) {
                if (manifest.length() > 1) {
                    manifest.append(',');
                }
                manifest.append('"').append(e.getKey()).append("\":\"").append(sha256(e.getValue()))
                    .append('"');
            }
        }
        Files.writeString(root.resolve("payload-hashes.json"), manifest.append('}').toString());
        return root;
    }

    static String sha256(byte[] bytes) {
        try {
            return HexFormat.of().formatHex(MessageDigest.getInstance("SHA-256").digest(bytes));
        } catch (java.security.NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }

    /** Two repositories, one campaign and two workflows that satisfy every relationship. */
    static SnapshotFixture standard(Path root) {
        return new SnapshotFixture(root).runShard(
            record("campaigns", "{\"id\":\"campaign:dashboard-sources:maintenance\",\"slug\":\"maintenance\","
                + "\"name\":\"Maintenance\",\"enabled\":true,\"workerCount\":3,\"rolloutPercent\":12.5,"
                + "\"observedAt\":\"2026-03-01T10:00:00Z\"}"),
            record("repositories", "{\"id\":\"repository:octo%2Fapi\",\"fullName\":\"Octo/API\","
                + "\"visibility\":\"private\",\"repositoryLink\":\"https://github.com/Octo/API\","
                + "\"observedAt\":\"2026-03-02T11:30:00.250+01:00\",\"ignoredUnknown\":{\"x\":1}}"),
            record("repositories", "{\"id\":\"repository:octo%2Fweb\",\"owner\":\"Octo\",\"name\":\"web\"}"),
            record("workflows", "{\"id\":\"workflow:octo%2Fapi%3A.github%2Fworkflows%2Fbuild.md\","
                + "\"repositoryId\":\"repository:octo%2Fapi\",\"path\":\".github/workflows/build.md\","
                + "\"campaign\":\"maintenance\",\"state\":\"active\"}"),
            record("workflows", "{\"id\":\"workflow:octo%2Fweb%3A.github%2Fworkflows%2Fdeploy.md\","
                + "\"repositoryId\":\"repository:octo%2Fweb\",\"state\":\"disabled\"}"))
            .recordShard();
    }
}
