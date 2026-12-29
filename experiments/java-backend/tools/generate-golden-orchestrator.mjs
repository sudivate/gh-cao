// Regenerates golden-orchestrator.json by running the shared JavaScript control resolver
// (comparison evidence only) over a synthetic inventory with a stubbed `gh`. Not run by Maven.
// Usage, from the repository root: node experiments/java-backend/tools/generate-golden-orchestrator.mjs
import { spawnSync } from "node:child_process";
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "../../..");
const { controlEnvironment, controlPolicy, controlProgram } = await import(`${root}/tests/helpers/control-precompute.mjs`);
const outputFile = resolve(dirname(fileURLToPath(import.meta.url)),
  "../src/test/resources/org/cao/backend/inventory/golden-orchestrator.json");

const workerSource = `---
safe-outputs:
  dispatch-workflow:
    workflows: [dependabot-update-planner, dependabot-other, dependabot-ghost]
---
`;

const inventory = [
  { id: 907, full_name: "acme/svc-907", archived: false, disabled: false, private: true, pushed_at: "2026-01-09T00:00:00Z", default_branch: "main" },
  { id: 3, full_name: "acme/Alpha.api", archived: false, disabled: false, private: true, pushed_at: null, default_branch: "main" },
  { id: 12, full_name: "acme/archived-12", archived: true, disabled: false, private: false, pushed_at: "2025-05-05T05:05:05Z", default_branch: "trunk" },
  { id: 8, full_name: "acme/disabled-8", archived: false, disabled: true, private: true, pushed_at: "2026-02-02T02:02:02Z", default_branch: "dev\"q\\x" },
  { id: 41, full_name: "acme/unicode-41", archived: false, disabled: false, private: true, pushed_at: "2026-03-03T03:03:03Z", default_branch: "bränch-é-日本-😀" },
  { id: 5, full_name: "acme/web", archived: false, disabled: false, private: false, pushed_at: "2026-04-04T04:04:04Z", default_branch: null },
  { id: 100, full_name: "acme/hundred", archived: false, disabled: false, private: true, pushed_at: "2026-05-05T05:05:05Z", default_branch: "main" },
  { id: 62, full_name: "acme/svc-62", archived: false, disabled: false, private: true, pushed_at: "2026-06-06T06:06:06Z", default_branch: "tab\tnl\n" },
];
const workflows = [
  { id: 1, name: "Update Planner", path: ".github/workflows/dependabot-update-planner.lock.yml", state: "active" },
  { id: 2, name: "Other", path: ".github/workflows/dependabot-other.lock.yml", state: "active" },
];
const WORKFLOW_SHA = "1111111111111111111111111111111111111111";
const configuredWorkers = ["dependabot-update-planner", "dependabot-other", "dependabot-ghost"];

const gh = `#!/bin/bash
set -euo pipefail
arguments="$*"
if [[ "$arguments" == "api repos/acme/control --jq .private" ]]; then printf 'true\\n'
elif [[ "$arguments" == *"contents/.github/workflows/cao.json"* ]]; then printf '%s' "$CONTROL_POLICY" | base64
elif [[ "$arguments" == *"contents/.github/workflows/dependabot.md"* ]]; then printf '%s\\n' "$CONTROL_SOURCE_B64"
elif [[ "$arguments" == *"actions/workflows?per_page=100"* ]]; then cat "$MOCK_WORKFLOWS"
elif [[ "$arguments" == *"/repos?"* ]]; then
  page=$(printf '%s' "$arguments" | sed -n 's/.*[?&]page=\\([0-9][0-9]*\\).*/\\1/p')
  if [[ "$page" == "1" ]]; then cat "$MOCK_INVENTORY"; fi
elif [[ "$arguments" == *"repos/acme/"* ]]; then
  endpoint=$(printf '%s' "$arguments" | grep -o 'repos/acme/[^ ?]*' | head -1)
  node -e '
    const fs = require("node:fs");
    const want = process.argv[1].slice(6).toLowerCase();
    const found = fs.readFileSync(process.env.MOCK_INVENTORY, "utf8").trim().split("\\n").map(JSON.parse)
      .find(r => r.full_name.toLowerCase() === want);
    if (!found) process.exit(2);
    console.log(JSON.stringify(found));' "$endpoint"
else printf 'unexpected gh invocation: %s\\n' "$arguments" >&2; exit 1; fi
`;

function run(name, policyOptions, request = {}, dispatchMax = 6) {
  const dir = mkdtempSync(join(tmpdir(), "java-golden-"));
  try {
    const runnerTemp = join(realpathSync(dir), "runner-temp");
    mkdirSync(join(runnerTemp, "cao"), { recursive: true });
    writeFileSync(join(dir, "inventory.jsonl"), inventory.map(r => JSON.stringify(r)).join("\n") + "\n");
    writeFileSync(join(dir, "workflows.jsonl"), workflows.map(r => JSON.stringify(r)).join("\n") + "\n");
    writeFileSync(join(dir, "gh"), gh);
    chmodSync(join(dir, "gh"), 0o755);
    writeFileSync(join(dir, "env"), "");
    writeFileSync(join(dir, "so"), "");
    const policy = controlPolicy(policyOptions);
    const env = controlEnvironment({
      ROLE: "orchestrator", TARGET_REPO: "", DISPATCH_MAX: String(dispatchMax), WORKER_CREDITS_PER_TARGET: "0",
      REQUESTED_MODE: request.mode ?? "", REQUESTED_MAX_REPOS: String(request.maxRepositories ?? ""),
      REQUESTED_ROLLOUT_PERCENT: String(request.rolloutPercent ?? ""),
      CONTROL_POLICY: policy, CONTROL_SOURCE_B64: Buffer.from(workerSource).toString("base64"),
      GITHUB_ENV: join(dir, "env"), GH_AW_SAFE_OUTPUTS: join(dir, "so"),
      MOCK_INVENTORY: join(dir, "inventory.jsonl"), MOCK_WORKFLOWS: join(dir, "workflows.jsonl"),
      PATH: `${dir}${delimiter}${process.env.PATH}`, RUNNER_TEMP: runnerTemp,
    });
    const resolved = spawnSync("node", [controlProgram(), "resolve-policy", "-"], { cwd: dir, encoding: "utf8", input: policy, env });
    if (resolved.status !== 0) throw new Error(`${name}: ${resolved.stderr}`);
    writeFileSync(join(runnerTemp, "cao", "effective-policy.json"), resolved.stdout);
    const result = spawnSync("node", [controlProgram(), "precompute"], { cwd: dir, encoding: "utf8", env });
    if (result.status !== 0) throw new Error(`${name}: ${result.stderr}`);
    return {
      name,
      controlRepository: "acme/control",
      workflowSha: WORKFLOW_SHA,
      campaign: "dependabot",
      request,
      dispatchMax,
      safeOutputRepository: "acme/control",
      policy: JSON.parse(policy),
      expected: JSON.parse(readFileSync("/tmp/gh-aw/agent/control-precompute.json", "utf8")),
    };
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

const workers = {
  "update-planner": { workflow: "dependabot-update-planner" },
  other: { workflow: "dependabot-other", "max-mode": "review" },
};
const base = { mode: "review", "max-repositories": 10, "rollout-percent": 100, workers };
const policy = (options) => ({ ...options, workerPolicy: null });
const cases = [
  run("organization-single-cell-rollout-50", policy({ inventory: { "max-scan-repositories": 100 },
    campaignPolicy: { ...base, "rollout-percent": 50, targets: { "acme/web": { mode: "review" } } } })),
  run("organization-cell-2-batch-1", policy({ inventory: { "max-scan-repositories": 100, "cell-count": 2, "cell-index": 1, "batch-size": 2, "batch-index": 1 },
    campaignPolicy: base })),
  run("allowed-repositories", policy({ scope: { "allowed-repositories": ["acme/web", "acme/Alpha.api", "acme/hundred"] },
    inventory: { "max-scan-repositories": 100 }, campaignPolicy: { ...base, "max-repositories": 2 } })),
  run("live-campaign-with-review-target", policy({ inventory: { "max-scan-repositories": 100 },
    campaignPolicy: { ...base, mode: "live", targets: { "acme/web": { mode: "review" }, "acme/hundred": { mode: "live" } } } })),
  run("request-narrows-mode-and-limits", policy({ inventory: { "max-scan-repositories": 100 },
    campaignPolicy: { ...base, mode: "live", targets: { "acme/hundred": { mode: "live" } } } }),
    { mode: "review", maxRepositories: 3, rolloutPercent: 40 }),
  run("dispatch-max-limits-targets", policy({ inventory: { "max-scan-repositories": 100 }, campaignPolicy: base }), {}, 5),
  run("rollout-40-rounds-up", policy({ inventory: { "max-scan-repositories": 100 },
    campaignPolicy: { ...base, "rollout-percent": 40, "max-repositories": 100 } }), {}, 100),
  run("dispatch-max-below-eligible-workers", policy({ inventory: { "max-scan-repositories": 100 },
    campaignPolicy: base }), {}, 1),
];
writeFileSync(outputFile, `${JSON.stringify({ inventory, workflows, configuredWorkers, cases }, null, 1)}\n`);
console.log(`wrote ${cases.length} cases to ${outputFile}`);
