import { fileURLToPath } from "node:url";
import { createStandardGroups } from "./lib/standard-suite.mjs";
import { formatSummary, runGroups } from "./lib/test-runner.mjs";

const root = fileURLToPath(new URL("../", import.meta.url));
const budgetMS = 3000;

try {
    const summary = await runGroups(createStandardGroups(root), {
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
