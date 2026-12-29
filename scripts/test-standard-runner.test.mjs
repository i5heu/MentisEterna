import assert from "node:assert/strict";
import { mkdtempSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

import {
    discoverExtensionTests,
    validateCorePackages,
    validateExtensionManifest,
    validateGoTests,
    validateJest,
    validateTap,
} from "./lib/standard-suite.mjs";
import { formatSummary, runGroups } from "./lib/test-runner.mjs";

const node = process.execPath;

test("runGroups captures successful output and validator details", async () => {
    const summary = await runGroups([{
        name: "successful group",
        command: node,
        args: ["-e", "console.log('hello')"],
        validate: ({ output }) => {
            assert.match(output, /hello/);
            return "1 test";
        },
    }], { budgetMS: 2000, concurrency: 1 });

    assert.equal(summary.ok, true);
    assert.equal(summary.results[0].details, "1 test");
    assert.match(summary.results[0].output, /hello/);
});

test("runGroups reports failure output and aborts sibling processes", async () => {
    const summary = await runGroups([
        {
            name: "failing group",
            command: node,
            args: ["-e", "console.error('boom'); console.log(JSON.stringify({ Action: 'output', Package: 'example', Output: 'json boom\\n' })); process.exit(7)"],
        },
        {
            name: "slow sibling",
            command: node,
            args: ["-e", "setTimeout(() => {}, 10000)"],
        },
    ], { budgetMS: 2000, concurrency: 2 });

    assert.equal(summary.ok, false);
    assert.equal(summary.results[0].error.code, "exit");
    assert.match(summary.results[0].output, /boom/);
    assert.match(summary.results[0].output, /json boom/);
    assert.doesNotMatch(summary.results[0].output, /"Action"/);
    assert.equal(summary.results[1].error.code, "aborted");
    assert.ok(summary.elapsedMS < 1500, `abort took ${summary.elapsedMS}ms`);
    assert.match(formatSummary(summary), /boom/);
});

test("runGroups kills a hung process group at the deadline", async () => {
    // The grandchild inherits the pipes, so a direct-child-only kill would delay close.
    const summary = await runGroups([{
        name: "hung group",
        command: node,
        args: ["-e", "const { spawn } = require('node:child_process'); spawn(process.execPath, ['-e', 'setTimeout(() => {}, 10000)'], { stdio: ['ignore', 'inherit', 'inherit'] }); setTimeout(() => {}, 10000)"],
    }], { budgetMS: 100, concurrency: 1 });

    assert.equal(summary.ok, false);
    assert.equal(summary.budgetExceeded, true);
    assert.equal(summary.results[0].error.code, "budget");
    assert.equal(summary.results[0].outputPipesDestroyed, undefined);
    assert.ok(summary.elapsedMS < 2000, `deadline took ${summary.elapsedMS}ms`);
    assert.match(formatSummary(summary), /time budget exceeded/);
});

test("runGroups bounds the wait when an escaped grandchild holds pipes", async () => {
    let escapedPID;
    try {
        const summary = await runGroups([{
            name: "escaped grandchild",
            command: node,
            args: ["-e", "const { spawn } = require('node:child_process'); const child = spawn(process.execPath, ['-e', 'setTimeout(() => {}, 10000)'], { detached: process.platform !== 'win32', stdio: ['ignore', 'inherit', 'inherit'] }); console.log(child.pid); setTimeout(() => {}, 10000)"],
        }], { budgetMS: 100, concurrency: 1 });

        const match = summary.results[0].output.match(/\b(\d+)\b/);
        escapedPID = Number(match?.[1]);
        assert.ok(Number.isInteger(escapedPID) && escapedPID > 0, `missing grandchild pid in ${summary.results[0].output}`);
        assert.equal(summary.results[0].error.code, "budget");
        assert.ok(summary.elapsedMS < 2000, `bounded kill took ${summary.elapsedMS}ms`);
        if (process.platform !== "win32") {
            assert.equal(summary.results[0].outputPipesDestroyed, true);
            assert.match(summary.results[0].error.message, /output pipes remained open/);
        }
    } finally {
        if (escapedPID) {
            try {
                process.kill(process.platform === "win32" ? escapedPID : -escapedPID, "SIGKILL");
            } catch (error) {
                if (error.code !== "ESRCH") {
                    throw error;
                }
            }
        }
    }
});

test("runGroups rejects a validator no-op", async () => {
    const summary = await runGroups([{
        name: "empty success",
        command: node,
        args: ["-e", ""],
        validate: () => {
            throw new Error("no tests ran");
        },
    }], { budgetMS: 1000, concurrency: 1 });

    assert.equal(summary.ok, false);
    assert.equal(summary.results[0].error.code, "validation");
    assert.match(formatSummary(summary), /no tests ran/);
});

test("runGroups marks queued groups as not run after a failure", async () => {
    const summary = await runGroups([
        { name: "failure", command: node, args: ["-e", "process.exit(1)"] },
        { name: "queued", command: node, args: ["-e", "console.log('must not run')"] },
    ], { budgetMS: 1000, concurrency: 1 });

    assert.equal(summary.results[1].error.code, "not-run");
    assert.equal(summary.results[1].output, "");
});

test("runGroups rejects missing required files before spawning", async () => {
    const summary = await runGroups([{
        name: "missing files",
        command: node,
        args: ["-e", "process.exit(99)"],
        requiredFiles: ["/definitely/missing/mentis-test-file"],
    }], { budgetMS: 1000, concurrency: 1 });

    assert.equal(summary.results[0].error.code, "files");
    assert.match(summary.results[0].error.message, /missing test files/);
});

test("runGroups rejects invalid concurrency before starting work", async () => {
    for (const concurrency of [0, -1, 1.5, Number.NaN, Number.POSITIVE_INFINITY]) {
        await assert.rejects(
            runGroups([{ name: "must not run", command: node, args: ["-e", "process.exit(99)"] }], {
                budgetMS: 1000,
                concurrency,
            }),
            /concurrency must be a positive integer/,
        );
    }
});

test("runGroups rejects truncated output and preserves its head and tail", async () => {
    const summary = await runGroups([{
        name: "noisy group",
        command: node,
        args: ["-e", "process.stdout.write('BEGIN' + 'x'.repeat(300000) + 'END')"],
    }], { budgetMS: 2000, concurrency: 1 });

    assert.equal(summary.ok, false);
    assert.equal(summary.results[0].error.code, "capture");
    assert.equal(summary.results[0].outputTruncated, true);
    assert.ok(summary.results[0].output.startsWith("BEGIN"));
    assert.ok(summary.results[0].output.endsWith("END"));
    assert.ok(summary.results[0].output.length < 300000);
    assert.match(summary.results[0].output, /characters elided/);
    assert.match(formatSummary(summary), /capture bound/);
});

test("runGroups keeps stdout and stderr lines separate", async () => {
    const summary = await runGroups([{
        name: "separate streams",
        command: node,
        args: ["-e", "process.stdout.write('=== RUN   TestA\\n'); process.stderr.write('noise'); process.stdout.write('--- PASS: TestA (0.00s)\\n')"],
        validate: ({ stdout, stderr }) => {
            assert.equal(stdout, "=== RUN   TestA\n--- PASS: TestA (0.00s)\n");
            assert.equal(stderr, "noise");
            return validateGoTests(stdout, ["TestA"]);
        },
    }], { budgetMS: 1000, concurrency: 1 });

    assert.equal(summary.ok, true);
    assert.equal(summary.results[0].details, "1 test");
});

test("formatSummary reports both ends of a long failure within its bound", async () => {
    const summary = await runGroups([{
        name: "long failure",
        command: node,
        args: ["-e", "process.stdout.write('BEGIN' + 'x'.repeat(300000) + 'END', () => process.exit(7))"],
    }], { budgetMS: 2000, concurrency: 1 });

    const formatted = formatSummary(summary);
    assert.match(formatted, /BEGIN/);
    assert.match(formatted, /END/);
    assert.match(formatted, /output elided/);
    assert.ok(formatted.length < 45000, `failure report took ${formatted.length} characters`);
});

test("Go validator requires every selected test to run and pass", () => {
    const output = "=== RUN   TestA\n--- PASS: TestA (0.00s)\n=== RUN   TestB\n--- PASS: TestB (0.00s)\n";
    assert.equal(validateGoTests(output, ["TestA", "TestB"]), "2 tests");
    assert.throws(() => validateGoTests(output, ["TestA", "TestMissing"]), /TestMissing/);
    assert.throws(() => validateGoTests("=== RUN   TestA\n", ["TestA"]), /TestA/);
    assert.throws(() => validateGoTests("", []), /must not be empty/);
});

test("core package validator attributes interleaved JSON and enforces exact counts", () => {
    const config = "github.com/i5heu/MentisEterna/internal/config";
    const tags = "github.com/i5heu/MentisEterna/internal/tags";
    const event = (action, packageName, testName) => JSON.stringify({
        Action: action,
        Package: packageName,
        ...(testName ? { Test: testName } : {}),
    });
    const configPass = [
        event("run", config, "TestConfig"),
        event("pass", config, "TestConfig"),
        event("pass", config),
    ];
    const output = [
        configPass[0],
        event("run", tags, "TestTags"),
        event("run", config, "TestConfig/subtest"),
        event("pass", tags, "TestTags"),
        event("pass", config, "TestConfig/subtest"),
        configPass[1],
        event("pass", tags),
        configPass[2],
    ].join("\n");
    const packages = [
        { path: "./internal/config", tests: 1 },
        { path: "./internal/tags", tests: 1 },
    ];
    assert.equal(validateCorePackages(output, packages), "2 packages, 2 tests");
    assert.throws(
        () => validateCorePackages(output, [...packages, { path: "./internal/mcp", tests: 1 }]),
        /internal\/mcp/,
    );
    assert.throws(() => validateCorePackages(output, [{ path: "./internal/config", tests: 1 }, { path: "./internal/tags", tests: 2 }]), /expected 2/);

    const tagsNoop = [...configPass, event("pass", tags)].join("\n");
    assert.throws(() => validateCorePackages(tagsNoop, packages), /internal\/tags.*started 0, passed 0/);

    const tagsSkipped = [
        ...configPass,
        event("run", tags, "TestTags"),
        event("skip", tags, "TestTags"),
        event("pass", tags),
    ].join("\n");
    assert.throws(() => validateCorePackages(tagsSkipped, packages), /internal\/tags.*started 1, passed 0/);

    const tagsPartial = [
        ...configPass,
        event("run", tags, "TestTags"),
        event("pass", tags, "TestTags"),
        event("run", tags, "TestTagsSkipped"),
        event("skip", tags, "TestTagsSkipped"),
        event("pass", tags),
    ].join("\n");
    assert.throws(
        () => validateCorePackages(tagsPartial, [{ path: "./internal/config", tests: 1 }, { path: "./internal/tags", tests: 2 }]),
        /internal\/tags.*started 2, passed 1, expected 2/,
    );
    assert.throws(() => validateCorePackages("", []), /must not be empty/);
});

test("Jest, TAP, and extension discovery validators enforce exact totals", async () => {
    assert.equal(validateJest("Test Suites: 2 passed, 2 total\nTests: 5 passed, 5 total", 2, 5), "2 suites, 5 tests");
    assert.throws(() => validateJest("Test Suites: 1 passed, 1 total\nTests: 5 passed, 5 total", 2, 5), /expected 2/);
    assert.throws(() => validateJest("Test Suites: 2 passed, 2 total\nTests: 4 passed, 4 total", 2, 5), /expected 5/);
    assert.throws(() => validateJest("", 0, 5), /positive integer/);

    const tap = "# tests 2\n# pass 2\n# fail 0";
    assert.equal(validateTap(tap, 2), "2 tests");
    assert.equal(validateTap(`# tests 99\n# pass 99\n# fail 0\n${tap}`, 2), "2 tests");
    assert.throws(() => validateTap(tap, 3), /expected 3/);
    assert.throws(() => validateTap("# tests 0\n# pass 0\n# fail 0", 0), /positive integer/);
    assert.throws(() => validateTap("# tests 2\n# pass 1\n# fail 1", 2), /fully passing/);

    assert.equal(validateExtensionManifest(["a.test.js", "nested/b.test.js"], ["nested/b.test.js", "a.test.js"]), "2 files");
    assert.throws(() => validateExtensionManifest(["a.test.js", "b.test.js"], ["a.test.js"]), /added: b.test.js/);
    assert.throws(() => validateExtensionManifest(["a.test.js"], ["a.test.js", "b.test.js"]), /missing: b.test.js/);
    assert.throws(() => validateExtensionManifest(["a.test.js"], ["a.test.js", "a.test.js"]), /duplicates: a.test.js/);

    const root = mkdtempSync(join(tmpdir(), "mentis-extension-discovery-"));
    try {
        mkdirSync(join(root, "nested", "deep"), { recursive: true });
        const source = "const test = require(\"node:test\"); test(\"discovered\", () => {});\n";
        writeFileSync(join(root, "root.test.js"), source);
        writeFileSync(join(root, "nested", "deep", "nested.test.js"), source);
        writeFileSync(join(root, "nested", "ignored.js"), "");
        assert.deepEqual(discoverExtensionTests(root), ["nested/deep/nested.test.js", "root.test.js"]);

        const pattern = `${root.replaceAll("\\", "/")}/**/*.test.js`;
        const summary = await runGroups([{
            name: "recursive extension discovery",
            command: node,
            args: ["--test", pattern],
            // Node refuses nested test runners while this inherited variable is set.
            env: { NODE_TEST_CONTEXT: undefined },
            validate: ({ output }) => validateTap(output, 2),
        }], { budgetMS: 2000, concurrency: 1 });
        assert.equal(summary.ok, true, formatSummary(summary));
        assert.throws(() => discoverExtensionTests(join(root, "missing")), /extension test directory not found/);
    } finally {
        rmSync(root, { recursive: true, force: true });
    }
});
