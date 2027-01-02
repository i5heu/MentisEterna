import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import { createStandardGroups } from "./lib/standard-suite.mjs";
import { formatSummary, runGroups } from "./lib/test-runner.mjs";

const root = fileURLToPath(new URL("../", import.meta.url));
const budgetMS = 5000;

const groups = createStandardGroups(root);

// --warmup runs the groups flagged `warmup` in the manifest once, ahead of the
// timed run, to populate their caches (e.g. the jest transform cache, cold on
// fresh CI runners after npm ci). Exit codes are ignored on purpose: the timed
// run re-runs and validates everything, so a warmup failure must not mask or
// replace the real result.
if (process.argv.includes("--warmup")) {
    for (const group of groups.filter((g) => g.warmup)) {
        console.log(`[standard] warmup: ${group.name} (results ignored)`);
        spawnSync(group.command, group.args, { cwd: group.cwd, stdio: "inherit" });
    }
    process.exit(0);
}

try {
    const summary = await runGroups(groups, {
        budgetMS,
        concurrency: 5,
    });
    console.log(formatSummary(summary));
    if (!summary.ok) {
        process.exitCode = 1;
    }
} catch (error) {
    console.error(`[standard] ${error.message}`);
    process.exitCode = 1;
}
