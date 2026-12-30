package org.cao.backend.canonical;

import java.io.IOException;
import java.nio.file.Path;

/** Public entry to the synthetic shard writer for tests in other packages. */
public final class ShardFixtures {
    private ShardFixtures() { }

    public static void writeStandard(Path directory, String completedAt) throws IOException {
        ShardFixture.standard(directory, completedAt);
    }
}
