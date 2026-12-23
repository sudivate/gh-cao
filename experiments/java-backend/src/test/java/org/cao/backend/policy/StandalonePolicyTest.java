package org.cao.backend.policy;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertThrows;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.nio.charset.StandardCharsets;
import org.junit.jupiter.api.Test;

class StandalonePolicyTest {
    private static final String CONTROL = "acme/control";
    private static final String REF = CONTROL + "/.github/workflows/audit.lock.yml@refs/heads/main";

    private static final ControlPolicy POLICY = parse("""
            {"version":1,"control-plane":{
              "scope":{"allowed-owners":["acme"],"allowed-repositories":["acme/one","acme/two"]},
              "inventory":{"cell-count":2,"cell-index":1,"batch-size":10},
              "defaults":{"mode":"review","max-repositories":10,"rollout-percent":80},
              "campaigns":{"audit":{"mode":"live"}},
              "workflows":{
                "audit":{"max-repositories":8,"rollout-percent":50,
                  "targets":{"acme/one":{"mode":"live"}}},
                "paused":{"enabled":false}}}}
            """);

    private static ControlPolicy parse(String json) {
        return PolicyParser.parse(json.getBytes(StandardCharsets.UTF_8));
    }

    private static StandaloneRequest request(String workflow, String ref, String target, String mode,
            Integer max, Integer rollout) {
        return new StandaloneRequest(CONTROL, workflow, ref, target, mode, max, rollout);
    }

    private static StandaloneRequest audit() {
        return request("audit", REF, null, null, null, null);
    }

    @Test
    void parsesWorkflowsAndInventoryWithDefaults() {
        assertEquals(new ControlPolicy.Inventory(1000, 2, 1, 10, 0), POLICY.inventory());
        assertEquals(Mode.LIVE, POLICY.workflows().get("audit").targets().get("acme/one"));
        assertEquals(ControlPolicy.Inventory.DEFAULTS,
                parse("{\"version\":1,\"control-plane\":{}}").inventory());
    }

    @Test
    void rejectsInvalidInventoryAndWorkflowDeclarations() {
        for (String bad : new String[] {
            "\"inventory\":{\"cell-count\":2,\"cell-index\":2}",
            "\"inventory\":{\"cell-count\":1001}",
            "\"inventory\":{\"batch-size\":0}",
            "\"inventory\":{\"max-scan-repositories\":100001}",
            "\"inventory\":{\"batch-index\":-1}",
            "\"inventory\":{\"cell\":1}",
            "\"workflows\":{\"Audit\":{}}",
            "\"workflows\":{\"a\":{\"workers\":{}}}",
            "\"workflows\":{\"a\":{\"mode\":\"debug\"}}",
            "\"workflows\":{\"a\":{\"max-mode\":\"debug\"}}",
            "\"workflows\":{\"a\":{\"engine\":\"copilot\"}}",
            "\"workflows\":{\"a\":{\"targets\":{\"acme/one\":{\"mode\":\"live\"},\"ACME/one\":{\"mode\":\"live\"}}}}",
            "\"scope\":{\"allowed-repositories\":[\"acme/one\"]},\"workflows\":{\"a\":{\"targets\":{\"acme/two\":{\"mode\":\"review\"}}}}",
            "\"scope\":{\"allowed-owners\":[\"acme\"]},\"campaigns\":{\"c\":{\"targets\":{\"evil/x\":{\"mode\":\"review\"}}}}",
        }) {
            assertThrows(PolicyException.class, () -> parse("{\"version\":1,\"control-plane\":{" + bad + "}}"), bad);
        }
    }

    @Test
    void undeclaredAndDisabledWorkflowsAreDeniedAndNeverFallBackToCampaigns() {
        StandaloneResolution campaignOnly = StandaloneResolver.resolve(POLICY,
                request("dependabot", CONTROL + "/.github/workflows/dependabot.lock.yml@refs/heads/main",
                        null, null, null, null));
        assertFalse(campaignOnly.authorized());
        assertEquals("workflow-undeclared", campaignOnly.reason());
        assertEquals("workflow-disabled", StandaloneResolver.resolve(POLICY,
                request("paused", CONTROL + "/.github/workflows/paused.lock.yml@refs/heads/main",
                        null, null, null, null)).reason());
        // `audit` is also a campaign declared live; the workflow policy must still resolve to review.
        assertEquals(Mode.REVIEW, StandaloneResolver.resolve(POLICY, audit()).mode());
    }

    @Test
    void workflowIdentityMustMatchTheCompiledWorkflowReference() {
        for (String ref : new String[] {null, "", CONTROL + "/.github/workflows/audit.lock.yml@",
            CONTROL + "/.github/workflows/other.lock.yml@refs/heads/main",
            "evil/control/.github/workflows/audit.lock.yml@refs/heads/main",
            CONTROL + "/.github/workflows/audit.yml@refs/heads/main"}) {
            assertThrows(PolicyException.class,
                    () -> StandaloneResolver.resolve(POLICY, request("audit", ref, null, null, null, null)), ref);
        }
        assertThrows(PolicyException.class,
                () -> StandaloneResolver.resolve(POLICY, request("Audit", REF, null, null, null, null)));
    }

    @Test
    void defaultsExactTargetCeilingAndRequestNarrowingAreCumulative() {
        StandaloneResolution inherited = StandaloneResolver.resolve(POLICY, audit());
        assertEquals(Mode.REVIEW, inherited.mode());
        assertEquals(8, inherited.maxRepositories());
        assertEquals(50, inherited.rolloutPercent());
        assertEquals(Mode.LIVE, inherited.targetModes().get("acme/one"));
        assertEquals(Mode.LIVE,
                StandaloneResolver.resolve(POLICY, request("audit", REF, "ACME/ONE", null, null, null)).mode());

        StandaloneResolution narrowed = StandaloneResolver.resolve(POLICY,
                request("audit", REF, null, "review", 3, 25));
        assertEquals(Mode.REVIEW, narrowed.targetModes().get("acme/one"));
        assertEquals(3, narrowed.maxRepositories());
        assertEquals(25, narrowed.rolloutPercent());

        ControlPolicy ceiling = parse("""
                {"version":1,"control-plane":{"workflows":{"audit":{"max-mode":"review","mode":"live",
                  "targets":{"acme/one":{"mode":"live"}}}}}}
                """);
        StandaloneResolution capped = StandaloneResolver.resolve(ceiling,
                request("audit", REF, "acme/one", null, null, null));
        assertEquals(Mode.REVIEW, capped.mode());
        assertEquals(Mode.REVIEW, capped.targetModes().get("acme/one"));
        assertThrows(PolicyException.class, () -> StandaloneResolver.resolve(ceiling,
                request("audit", REF, "acme/one", "live", null, null)));
    }

    @Test
    void wideningDebugAndOutOfScopeRequestsAreFatal() {
        assertThrows(PolicyException.class,
                () -> StandaloneResolver.resolve(POLICY, request("audit", REF, null, "live", null, null)));
        assertThrows(PolicyException.class,
                () -> StandaloneResolver.resolve(POLICY, request("audit", REF, null, "debug", null, null)));
        assertThrows(PolicyException.class,
                () -> StandaloneResolver.resolve(POLICY, request("audit", REF, null, null, 9, null)));
        assertThrows(PolicyException.class,
                () -> StandaloneResolver.resolve(POLICY, request("audit", REF, null, null, null, 51)));
        assertThrows(PolicyException.class,
                () -> StandaloneResolver.resolve(POLICY, request("audit", REF, "acme/three", null, null, null)));
        assertThrows(PolicyException.class,
                () -> StandaloneResolver.resolve(POLICY, request("audit", REF, "evil/one", null, null, null)));
        assertTrue(StandaloneResolver.resolve(POLICY, request("audit", REF, "ACME/two", null, null, null))
                .authorized());
    }
}
