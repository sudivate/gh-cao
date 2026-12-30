package org.cao.backend.canonical;

import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.security.MessageDigest;
import java.util.HexFormat;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/** Writes a synthetic canonical snapshot directory (never real data) for ingestion tests. */
final class ShardFixture {
    static final String REPO = "github:repository:1001";
    static final String WORKFLOW = "github:workflow:2001";
    static final String RUN = "github:run:octo/api:3001";

    private final Path directory;
    private final Map<String, String> manifest = new LinkedHashMap<>();

    ShardFixture(Path directory) {
        this.directory = directory;
    }

    static String repository(String id, String observedAt) {
        return record("repositories", "{\"id\":\"" + id + "\",\"owner\":\"octo\",\"name\":\"api\","
            + "\"visibility\":\"private\",\"observedAt\":\"" + observedAt + "\"}");
    }

    static String workflow(String id, String repositoryId) {
        return record("workflows", "{\"id\":\"" + id + "\",\"repositoryId\":\"" + repositoryId
            + "\",\"path\":\".github/workflows/review.md\",\"state\":\"active\"}");
    }

    static String run(String id, String repositoryId, String workflowId, String completedAt) {
        return record("runs", "{\"id\":\"" + id + "\",\"repositoryId\":\"" + repositoryId
            + "\",\"workflowId\":\"" + workflowId + "\",\"githubRunId\":\"" + id.substring(id.lastIndexOf(':') + 1) + "\",\"attempt\":2,"
            + "\"event\":\"workflow_dispatch\",\"status\":\"completed\",\"conclusion\":null,"
            + "\"completedAt\":\"" + completedAt + "\"}");
    }

    static String record(String collection, String json) {
        return "{\"kind\":\"record\",\"collection\":\"" + collection + "\",\"record\":" + json + "}";
    }

    static String header(int schema, long records) {
        return "{\"kind\":\"metadata\",\"schemaVersion\":" + schema + ",\"phase\":\"runs\",\"records\":"
            + records + "}";
    }

    /** Standard valid snapshot of one repository, workflow and run. */
    static ShardFixture standard(Path directory, String completedAt) throws IOException {
        ShardFixture fixture = new ShardFixture(directory);
        fixture.shard("gh-aw-logs-runs/a.jsonl", 39, List.of(
            repository(REPO, "2026-10-02T14:00:00.000Z"), workflow(WORKFLOW, REPO),
            run(RUN, REPO, WORKFLOW, completedAt)));
        fixture.writeManifest();
        return fixture;
    }

    ShardFixture shard(String name, int schema, List<String> records) throws IOException {
        StringBuilder body = new StringBuilder(header(schema, records.size())).append('\n');
        records.forEach(r -> body.append(r).append('\n'));
        return raw(name, body.toString());
    }

    ShardFixture raw(String name, String content) throws IOException {
        byte[] bytes = content.getBytes(StandardCharsets.UTF_8);
        Path path = directory.resolve(name);
        Files.createDirectories(path.getParent());
        Files.write(path, bytes);
        manifest.put(name, hash(bytes));
        return this;
    }

    ShardFixture manifestEntry(String name, String hash) {
        manifest.put(name, hash);
        return this;
    }

    void writeManifest() throws IOException {
        StringBuilder json = new StringBuilder("{");
        manifest.forEach((k, v) -> json.append(json.length() > 1 ? "," : "").append('"').append(k.replace("\\", "\\\\"))
            .append("\":\"").append(v).append('"'));
        Files.writeString(directory.resolve("payload-hashes.json"), json.append('}').toString());
    }

    static String hash(byte[] bytes) {
        try {
            return HexFormat.of().formatHex(MessageDigest.getInstance("SHA-256").digest(bytes));
        } catch (java.security.NoSuchAlgorithmException e) {
            throw new IllegalStateException(e);
        }
    }
}
