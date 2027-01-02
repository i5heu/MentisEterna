import { readdirSync } from "node:fs";
import { join } from "node:path";

const mediaTests = [
    "TestDecryptToWriterRejectsForgedLengths",
    "TestReadPlaintextPrefixExactAndOversize",
    "TestRunOCRForFileCapsModelOutputAndCleansTemp",
    "TestRunSTTForFileCapsModelOutputAndCleansTemp",
    "TestParseSTTDurationRejectsInvalidValues",
    "TestSTTChunkWindowAtHugeDurationIsLazy",
    "TestMergeTranscriptionsWithLimit",
    "TestExtractPDFSearchTextStopsAtCapBeforeMalformedSuffix",
    "TestExtractPDFSearchTextExactCapWithEmptyPage",
    "TestMediaEntryPointsHonorCancellationDuringModel",
    "TestExtractPDFSearchTextReaderContextCanceled",
];

const llmTests = [
    "TestReadLimitedMediaResponseExactAndOversize",
    "TestMediaClientsRejectOversizeResponses",
    "TestCallStatsRecordersAreClientOwned",
    "TestBatchClientInheritsCallStatsRecorder",
];

const corePackages = [
    { path: "./internal/config", tests: 18 },
    { path: "./internal/tags", tests: 5 },
    { path: "./internal/mcp", tests: 22 },
    { path: "./pkg/notetype/example", tests: 6 },
];

const frontendSuites = [
    "src/__tests__/registry.test.js",
    "src/__tests__/noteTypePicker.test.js",
    "src/__tests__/sw.test.js",
    "src/__tests__/taskEventBus.test.js",
    "src/__tests__/useNoteTypeSync.test.js",
    "src/__tests__/useTaskStatusActions.test.js",
    "src/__tests__/useThreadSidebar.test.js",
    "src/note-types/gridfinity/__tests__/dashboard.test.js",
    "src/note-types/llm_inferencer/__tests__/apiKey.test.js",
    "src/note-types/llm_inferencer/__tests__/usages.test.js",
    "src/note-types/rss/__tests__/decisions.test.js",
    "src/note-types/taskoverview/__tests__/taskScoring.test.js",
];
const frontendTestCount = 149;

const extensionTests = [
    "background.test.js",
    "browser.test.js",
    "content.test.js",
    "contract.test.js",
    "manifest.test.js",
    "shared.test.js",
];
const extensionTestCount = 47;
const runnerTestCount = 14;

function escapeRegExp(value) {
    return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function requireNonEmpty(name, values) {
    if (values.length === 0) {
        throw new Error(`${name} must not be empty`);
    }
}

function requirePositiveCount(name, value) {
    if (!Number.isInteger(value) || value <= 0) {
        throw new Error(`${name} must be a positive integer`);
    }
}

function countLabel(count, noun) {
    return `${count} ${noun}${count === 1 ? "" : "s"}`;
}

function lastMatch(output, regex) {
    return Array.from(output.matchAll(regex)).at(-1);
}

export function discoverExtensionTests(dir, prefix = "") {
    let entries;
    try {
        entries = readdirSync(dir, { withFileTypes: true });
    } catch (error) {
        if (error.code === "ENOENT") {
            throw new Error(`extension test directory not found: ${dir}`, { cause: error });
        }
        throw error;
    }
    const files = [];
    for (const entry of entries) {
        const name = prefix ? `${prefix}/${entry.name}` : entry.name;
        if (entry.isDirectory()) {
            files.push(...discoverExtensionTests(join(dir, entry.name), name));
        } else if (entry.isFile() && entry.name.endsWith(".test.js")) {
            files.push(name);
        }
    }
    return files.sort();
}

export function validateExtensionManifest(discovered, manifest) {
    requireNonEmpty("discovered extension test files", discovered);
    requireNonEmpty("extension test manifest", manifest);
    const added = discovered.filter((name) => !manifest.includes(name));
    const missing = manifest.filter((name) => !discovered.includes(name));
    const duplicates = manifest.filter((name, index) => manifest.indexOf(name) !== index);
    if (added.length > 0 || missing.length > 0 || duplicates.length > 0 || discovered.length !== manifest.length) {
        throw new Error(`extension test manifest drift (added: ${added.join(", ") || "none"}; missing: ${missing.join(", ") || "none"}; duplicates: ${duplicates.join(", ") || "none"})`);
    }
    return countLabel(manifest.length, "file");
}

function testRegex(tests) {
    requireNonEmpty("Go test selection", tests);
    return `^(?:${tests.map(escapeRegExp).join("|")})$`;
}

export function validateGoTests(output, expected) {
    requireNonEmpty("Go test validation", expected);
    const started = new Set(Array.from(output.matchAll(/^=== RUN   (\S+)/gm), (match) => match[1]));
    const passed = new Set(Array.from(output.matchAll(/^--- PASS: (\S+)/gm), (match) => match[1]));
    const missing = expected.filter((name) => !started.has(name) || !passed.has(name));
    if (missing.length > 0) {
        throw new Error(`selected tests did not run and pass: ${missing.join(", ")}`);
    }
    return countLabel(expected.length, "test");
}

export function validateCorePackages(output, packages) {
    requireNonEmpty("core package validation", packages);
    for (const pkg of packages) {
        if (!pkg || typeof pkg.path !== "string" || pkg.path.length === 0) {
            throw new Error("core package paths must not be empty");
        }
        requirePositiveCount(`core test count for ${pkg.path}`, pkg.tests);
    }

    const results = new Map();
    for (const line of output.split(/\r?\n/)) {
        let event;
        try {
            event = JSON.parse(line);
        } catch {
            continue;
        }
        if (!event || typeof event.Package !== "string") {
            continue;
        }
        const result = results.get(event.Package) || { started: 0, passed: 0, ok: false };
        if (event.Action === "run" && typeof event.Test === "string" && !event.Test.includes("/")) {
            result.started += 1;
        } else if (event.Action === "pass" && typeof event.Test === "string" && !event.Test.includes("/")) {
            result.passed += 1;
        } else if (event.Action === "pass" && !event.Test) {
            result.ok = true;
        } else if ((event.Action === "fail" || event.Action === "skip") && !event.Test) {
            result.ok = false;
        }
        results.set(event.Package, result);
    }

    const resultFor = (packagePath) => {
        const suffix = packagePath.replace(/^\.\//, "");
        return Array.from(results.entries()).find(([path]) => path === suffix || path.endsWith(`/${suffix}`));
    };
    const missing = packages.filter((pkg) => {
        const result = resultFor(pkg.path);
        return !result || !result[1].ok;
    });
    if (missing.length > 0) {
        throw new Error(`packages did not report passing tests: ${missing.map((pkg) => pkg.path).join(", ")}`);
    }
    const mismatched = packages.filter((pkg) => {
        const result = resultFor(pkg.path)[1];
        return result.started !== pkg.tests || result.passed !== pkg.tests;
    });
    if (mismatched.length > 0) {
        const details = mismatched.map((pkg) => {
            const result = resultFor(pkg.path)[1];
            return `${pkg.path} (started ${result.started}, passed ${result.passed}, expected ${pkg.tests})`;
        });
        throw new Error(`core package test counts did not match: ${details.join("; ")}`);
    }
    const totalTests = packages.reduce((total, pkg) => total + pkg.tests, 0);
    return `${countLabel(packages.length, "package")}, ${countLabel(totalTests, "test")}`;
}

export function validateJest(output, expectedSuites, expectedTests) {
    requirePositiveCount("Jest suite validation", expectedSuites);
    requirePositiveCount("Jest test validation", expectedTests);
    const suites = lastMatch(output, /Test Suites:\s*(\d+) passed,\s*(\d+) total/g);
    if (!suites || Number(suites[1]) !== expectedSuites || Number(suites[2]) !== expectedSuites) {
        throw new Error(`expected ${expectedSuites} passing Jest suites`);
    }
    const tests = lastMatch(output, /Tests:\s*(\d+) passed,\s*(\d+) total/g);
    if (!tests || Number(tests[1]) !== expectedTests || Number(tests[2]) !== expectedTests) {
        throw new Error(`expected ${expectedTests} passing Jest tests`);
    }
    return `${countLabel(expectedSuites, "suite")}, ${countLabel(expectedTests, "test")}`;
}

export function validateTap(output, expectedTests) {
    requirePositiveCount("TAP test validation", expectedTests);
    const tests = lastMatch(output, /^# tests (\d+)$/gm);
    const passed = lastMatch(output, /^# pass (\d+)$/gm);
    const failed = lastMatch(output, /^# fail (\d+)$/gm);
    if (!tests || !passed || !failed) {
        throw new Error("TAP summary is missing");
    }
    if (Number(tests[1]) !== expectedTests) {
        throw new Error(`expected ${expectedTests} TAP tests, saw ${tests[1]}`);
    }
    if (Number(passed[1]) !== expectedTests || Number(failed[1]) !== 0) {
        throw new Error("TAP output does not show a fully passing suite");
    }
    return countLabel(expectedTests, "test");
}

export function createStandardGroups(root, env = process.env) {
    requireNonEmpty("media test manifest", mediaTests);
    requireNonEmpty("LLM test manifest", llmTests);
    requireNonEmpty("core package manifest", corePackages);
    requireNonEmpty("frontend suite manifest", frontendSuites);
    requireNonEmpty("extension test manifest", extensionTests);
    requirePositiveCount("frontend test manifest", frontendTestCount);
    requirePositiveCount("extension test manifest", extensionTestCount);
    requirePositiveCount("runner test manifest", runnerTestCount);
    const go = env.GO || "go";
    const frontendDir = join(root, "frontend");
    const jestBin = join(frontendDir, "node_modules", "jest", "bin", "jest.js");
    const frontendFiles = frontendSuites.map((suite) => join(frontendDir, suite));
    const extensionDir = join(root, "browser-extension", "tests");
    validateExtensionManifest(discoverExtensionTests(extensionDir), extensionTests);
    const extensionFiles = extensionTests.map((name) => join(extensionDir, name));
    const runnerTests = join(root, "scripts", "test-standard-runner.test.mjs");
    const cwd = { cwd: root };

    return [
        {
            name: "media regressions",
            command: go,
            args: ["-C", root, "test", "-v", "-run", testRegex(mediaTests), "-count=1", "./internal/media"],
            validate: ({ output }) => validateGoTests(output, mediaTests),
            ...cwd,
        },
        {
            name: "LLM regressions",
            command: go,
            args: ["-C", root, "test", "-v", "-run", testRegex(llmTests), "-count=1", "./internal/llm"],
            validate: ({ output }) => validateGoTests(output, llmTests),
            ...cwd,
        },
        {
            name: "core Go packages",
            command: go,
            args: ["-C", root, "test", "-v", "-json", "-count=1", ...corePackages.map((pkg) => pkg.path)],
            validate: ({ stdout }) => validateCorePackages(stdout, corePackages),
            ...cwd,
        },
        {
            name: "frontend suites",
            // warmup: the jest transform cache lives outside node_modules and is
            // cold on every fresh CI runner (npm ci does not populate it), so the
            // timed run would pay single-threaded babel transforms inside the
            // budget. `test-standard.mjs --warmup` runs flagged groups once
            // beforehand to populate it; results are ignored there on purpose.
            warmup: true,
            command: process.execPath,
            args: [jestBin, "--runInBand", "--ci", "--colors=false", ...frontendSuites],
            requiredFiles: [jestBin, ...frontendFiles],
            validate: ({ output }) => validateJest(output, frontendSuites.length, frontendTestCount),
            cwd: frontendDir,
        },
        {
            name: "extension unit tests",
            command: process.execPath,
            args: ["--test", ...extensionFiles],
            requiredFiles: extensionFiles,
            validate: ({ output }) => validateTap(output, extensionTestCount),
            ...cwd,
        },
        {
            name: "runner self-tests",
            command: process.execPath,
            args: ["--test", runnerTests],
            requiredFiles: [runnerTests],
            validate: ({ output }) => validateTap(output, runnerTestCount),
            ...cwd,
        },
    ];
}
