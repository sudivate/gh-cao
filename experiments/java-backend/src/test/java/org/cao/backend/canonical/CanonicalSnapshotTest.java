package org.cao.backend.canonical;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.List;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;

/** Manifest verification and record validation (specs/dashboard-data.md sections 5.2, 7-9, 36). */
class CanonicalSnapshotTest {
    @TempDir
    Path dir;

    private String rejection(Runnable action) {
        return assertThrows(CanonicalInputException.class, action::run).getMessage();
    }

    @Test
    void verifiedSnapshotDecodesRowsAndKeepsAbsentDistinctFromNull() throws IOException {
        ShardFixture.standard(dir, "2026-10-02T14:25:38.957Z");
        CanonicalSnapshot snapshot = CanonicalSnapshot.read(dir);
        assertEquals(3, snapshot.rows().size());
        assertTrue(snapshot.dataRevision().startsWith("sha256:"));
        CanonicalCollection.Bound run = snapshot.rows().get(2).bound();
        // conclusion is an explicit null (present, bit 1); modelId is absent (bit 0).
        String bits = run.presentFields();
        assertEquals('1', bits.charAt(7));
        assertNull(run.values()[7]);
        assertEquals('0', bits.charAt(13));
        assertEquals(2L, run.values()[4]);
    }

    @Test
    void revisionIsStableForIdenticalContentAndChangesWithContent() throws IOException {
        Path other = Files.createDirectory(dir.resolve("copy"));
        ShardFixture.standard(dir, "2026-10-02T14:25:38.957Z");
        ShardFixture.standard(other, "2026-10-02T14:25:38.957Z");
        assertEquals(CanonicalSnapshot.read(dir).dataRevision(), CanonicalSnapshot.read(other).dataRevision());
        Path changed = Files.createDirectory(dir.resolve("changed"));
        ShardFixture.standard(changed, "2026-10-03T00:00:00Z");
        assertTrue(!CanonicalSnapshot.read(dir).dataRevision()
            .equals(CanonicalSnapshot.read(changed).dataRevision()));
    }

    @Test
    void tamperedShardNeverActivates() throws IOException {
        ShardFixture.standard(dir, "2026-10-02T14:25:38.957Z");
        Path shard = dir.resolve("gh-aw-logs-runs/a.jsonl");
        Files.writeString(shard, Files.readString(shard).replace("workflow_dispatch", "schedule"));
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("payload hash mismatch"));
    }

    @Test
    void manifestEvidenceFailsClosed() throws IOException {
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("payload manifest"));
        ShardFixture empty = new ShardFixture(dir);
        empty.writeManifest();
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("nonempty object"));
        Files.writeString(dir.resolve("payload-hashes.json"), "{\"a\":\"" + "0".repeat(64)
            + "\",\"a\":\"" + "1".repeat(64) + "\"}");
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("duplicate keys"));
    }

    @Test
    void unsafeNamesAndBadHashesAreRejected() throws IOException {
        for (String name : List.of("../escape.jsonl", "/abs.jsonl", "gh-aw-logs-runs/../x.jsonl",
            "gh-aw-logs-runs\\x.jsonl", "gh-aw-logs-runs//x.jsonl")) {
            ShardFixture f = new ShardFixture(dir).manifestEntry(name, "0".repeat(64));
            f.writeManifest();
            assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("unsafe"), name);
        }
        new ShardFixture(dir).manifestEntry("gh-aw-logs-runs/a.jsonl", "abc").writeManifest();
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("not SHA-256"));
    }

    @Test
    void runShardsAreRequiredAndRawActivityIsUnsupported() throws IOException {
        new ShardFixture(dir).shard("gh-aw-logs-records/r.jsonl", 39, List.of()).writeManifest();
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("run-information shards"));
        new ShardFixture(dir).raw("gh-aw-logs-shards/raw.jsonl", "{}\n").writeManifest();
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("raw activity JSONL"));
    }

    @Test
    void manifestedFileMustExistAndNotBeASymlink() throws IOException {
        ShardFixture.standard(dir, "2026-10-02T14:25:38.957Z");
        Path shard = dir.resolve("gh-aw-logs-runs/a.jsonl");
        Path target = dir.resolve("target.jsonl");
        Files.move(shard, target);
        Files.createSymbolicLink(shard, target);
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("not a regular file"));
        Files.delete(shard);
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("not a regular file"));
    }

    @Test
    void unsupportedSchemaAndCollectionsFailExplicitly() throws IOException {
        new ShardFixture(dir).shard("gh-aw-logs-runs/a.jsonl", 38, List.of()).writeManifest();
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("unsupported canonical schemaVersion"));
        new ShardFixture(dir).shard("gh-aw-logs-runs/a.jsonl", 39,
            List.of(ShardFixture.record("tools", "{\"id\":\"t\"}"))).writeManifest();
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("not supported by the Java backend"));
    }

    @Test
    void malformedEnvelopesAndCountsAreRejected() throws IOException {
        new ShardFixture(dir).raw("gh-aw-logs-runs/a.jsonl",
            ShardFixture.record("repositories", "{\"id\":\"r\"}") + "\n").writeManifest();
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("missing metadata header"));
        new ShardFixture(dir).raw("gh-aw-logs-runs/a.jsonl", ShardFixture.header(39, 2) + "\n"
            + ShardFixture.repository("r", "2026-10-02T14:00:00Z") + "\n").writeManifest();
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("record count"));
        new ShardFixture(dir).raw("gh-aw-logs-runs/a.jsonl", "not json\n").writeManifest();
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("valid canonical JSON"));
    }

    @Test
    void recordFieldsAreTypedAndNeverCoerced() throws IOException {
        List<String> bad = List.of(
            "{\"id\":\"\"}",
            "{\"id\":5}",
            "{\"id\":\"r\",\"observedAt\":\"yesterday\"}",
            "{\"id\":\"r\",\"observedAt\":\"2026-13-40T00:00:00Z\"}",
            "{\"id\":\"r\",\"name\":\"a\\u0000b\"}",
            "{\"id\":\"r\",\"name\":\"\\ud800\"}");
        for (String json : bad) {
            new ShardFixture(dir).shard("gh-aw-logs-runs/a.jsonl", 39,
                List.of(ShardFixture.record("repositories", json))).writeManifest();
            rejection(() -> CanonicalSnapshot.read(dir));
        }
        new ShardFixture(dir).shard("gh-aw-logs-runs/a.jsonl", 39, List.of(ShardFixture.record("runs",
            "{\"id\":\"r\",\"repositoryId\":\"x\",\"workflowId\":\"w\",\"attempt\":0}"))).writeManifest();
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("positive integer"));
        new ShardFixture(dir).shard("gh-aw-logs-runs/a.jsonl", 39, List.of(ShardFixture.record("runs",
            "{\"id\":\"r\",\"repositoryId\":\"x\",\"attempt\":1.5}"))).writeManifest();
        rejection(() -> CanonicalSnapshot.read(dir));
        new ShardFixture(dir).shard("gh-aw-logs-runs/a.jsonl", 39, List.of(ShardFixture.record("runs",
            "{\"id\":\"r\",\"repositoryId\":\"x\"}"))).writeManifest();
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("workflowId"));
    }

    @Test
    void runIdentityMustEndInItsGithubRunIdAndAttemptDoesNotSplitIt() throws IOException {
        new ShardFixture(dir).shard("gh-aw-logs-runs/a.jsonl", 39, List.of(ShardFixture.record("runs",
            "{\"id\":\"github:run:octo/api:3001\",\"repositoryId\":\"x\",\"workflowId\":\"w\","
                + "\"githubRunId\":\"9999\",\"attempt\":1}"))).writeManifest();
        assertTrue(rejection(() -> CanonicalSnapshot.read(dir)).contains("does not match its githubRunId"));
    }
}
