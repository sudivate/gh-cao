package org.cao.backend.canonical;

import java.io.IOException;
import java.nio.file.Path;

/** Lets tests outside this package write the synthetic standard snapshot. */
public final class SnapshotFixtureAccess {
    private SnapshotFixtureAccess() { }

    public static void writeStandard(Path directory) throws IOException {
        SnapshotFixture.standard(directory).write();
    }
}
