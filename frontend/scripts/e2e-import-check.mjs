#!/usr/bin/env node
// E2E suite integrity guard (CI + local).
//
// The `lib/` .gitignore accident: the root .gitignore pattern `lib/` (meant
// for the prebuilt SQLite extension) silently ignored
// `frontend/scripts/e2e/lib/` — the suite's entire shared library shipped
// nowhere and no test noticed, because nothing ever imported it from a
// fresh checkout. This guard makes that class of invisible breakage fail
// loudly, without running the suite itself:
//
//   1. both runner entry points must PARSE (they self-execute on import,
//      so only `node --check` them — never import them);
//   2. every scripts/e2e/lib/*.mjs and scripts/e2e/specs/*.mjs must IMPORT
//      from a fresh tree (missing file, broken path, syntax error → fail);
//   3. every spec must export a usable default ({ name, run });
//   4. the runner's specFiles list and the specs/ directory must match
//      exactly — a typo'd or forgotten entry means a spec silently never
//      runs;
//   5. every suite file must be TRACKED by git — an ignored file passes
//      checks 1–4 locally and then vanishes on CI/fresh clone, which is
//      exactly how the accident shipped.
//
// Usage: node scripts/e2e-import-check.mjs   (exit 0 = intact)

import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const scriptDir = path.dirname(fileURLToPath(import.meta.url));
const e2eDir = path.join(scriptDir, "e2e");
const specsDir = path.join(e2eDir, "specs");
const libDir = path.join(e2eDir, "lib");
const runnerPath = path.join(scriptDir, "e2e-run.mjs");

const problems = [];
const fail = (msg) => problems.push(msg);

// --- 1. entry points parse ----------------------------------------------------
for (const entry of ["e2e-run.mjs", "e2e-verify.mjs"]) {
    try {
        execFileSync(process.execPath, ["--check", path.join(scriptDir, entry)], { stdio: "pipe" });
    } catch (e) {
        fail(`${entry} does not parse: ${String(e.stderr || e.message).split("\n")[0]}`);
    }
}

// --- 2+3. every module imports, specs have a usable default -------------------
const libFiles = fs.existsSync(libDir) ? fs.readdirSync(libDir).filter((f) => f.endsWith(".mjs")).sort() : [];
const specFiles = fs.existsSync(specsDir) ? fs.readdirSync(specsDir).filter((f) => f.endsWith(".mjs")).sort() : [];

if (libFiles.length === 0) fail("scripts/e2e/lib/ is empty or missing — the suite's shared library is gone");
if (specFiles.length === 0) fail("scripts/e2e/specs/ is empty or missing");

// The runner entry points self-execute on import, so their OWN relative
// imports are checked statically instead: a lib file only the runner uses
// (mockfeed.mjs!) would otherwise be invisible to this guard.
for (const entry of ["e2e-run.mjs", "e2e-verify.mjs"]) {
    const entryPath = path.join(scriptDir, entry);
    const src = fs.readFileSync(entryPath, "utf8");
    for (const m of src.matchAll(/from\s+"(\.[^"]+)"/g)) {
        const target = path.resolve(scriptDir, m[1]);
        if (!fs.existsSync(target)) {
            fail(`${entry} imports "${m[1]}" but that path does not exist`);
        }
    }
}

for (const f of libFiles) {
    try {
        await import(path.join(libDir, f));
    } catch (e) {
        fail(`lib/${f} does not import: ${e.message}`);
    }
}

const specNames = [];
for (const f of specFiles) {
    let mod;
    try {
        mod = await import(path.join(specsDir, f));
    } catch (e) {
        fail(`specs/${f} does not import: ${e.message}`);
        continue;
    }
    const spec = mod.default;
    if (!spec || typeof spec !== "object" || typeof spec.run !== "function" || typeof spec.name !== "string") {
        fail(`specs/${f} must default-export { name: string, run: function }`);
        continue;
    }
    specNames.push(`${spec.name} (${f})`);
}

// --- 4. the runner's specFiles list matches the specs/ directory ---------------
const listed = (() => {
    const src = fs.readFileSync(runnerPath, "utf8");
    const m = src.match(/const specFiles = \[([\s\S]*?)\];/);
    if (!m) {
        fail("could not find the specFiles array in e2e-run.mjs (was it renamed?)");
        return null;
    }
    return [...m[1].matchAll(/"([^"]+\.mjs)"/g)].map((x) => x[1]);
})();
if (listed) {
    for (const f of listed) {
        if (!specFiles.includes(f)) fail(`e2e-run.mjs lists "${f}" but specs/${f} does not exist`);
    }
    for (const f of specFiles) {
        if (!listed.includes(f)) fail(`specs/${f} is never run: add it to specFiles in e2e-run.mjs`);
    }
}

// --- 5. every suite file is tracked by git -------------------------------------
// The class of the original accident: a file can pass every check above
// locally while being invisible to a fresh clone (gitignore). On CI the
// checkout only contains tracked files, but checking here too catches it
// before the push.
const repoRel = (p) => path.relative(path.join(scriptDir, "..", ".."), p);
const suiteFiles = [
    ...libFiles.map((f) => path.join(libDir, f)),
    ...specFiles.map((f) => path.join(specsDir, f)),
    runnerPath,
    path.join(scriptDir, "e2e-verify.mjs"),
    path.join(scriptDir, "e2e-import-check.mjs"),
].map(repoRel);
let tracked;
try {
    tracked = new Set(
        execFileSync("git", ["ls-files", "--", ...suiteFiles], {
            cwd: path.join(scriptDir, "..", ".."),
            encoding: "utf8",
        })
            .split("\n")
            .filter(Boolean),
    );
} catch (e) {
    fail(`git ls-files failed (not a git checkout?): ${e.message}`);
}
if (tracked) {
    for (const rel of suiteFiles) {
        if (!tracked.has(rel)) {
            fail(`${rel} is NOT tracked by git — git add it, or fix .gitignore (the original lib/ accident)`);
        }
    }
    // The inverse accident: a file tracked in git but deleted locally
    // (or a bad merge) — CI's checkout would have it, but the local suite
    // would crash at startup.
    const repoRoot = path.join(scriptDir, "..", "..");
    const allTracked = execFileSync(
        "git",
        ["ls-files", "--", "frontend/scripts/e2e", "frontend/scripts/e2e-run.mjs", "frontend/scripts/e2e-verify.mjs"],
        { cwd: repoRoot, encoding: "utf8" },
    )
        .split("\n")
        .filter(Boolean);
    for (const rel of allTracked) {
        if (!fs.existsSync(path.join(repoRoot, rel))) {
            fail(`${rel} is tracked by git but MISSING from the working tree`);
        }
    }
}

// --- report --------------------------------------------------------------------
if (problems.length) {
    console.error(`[e2e-import-check] FAIL — ${problems.length} problem(s):`);
    for (const p of problems) console.error(`  - ${p}`);
    process.exit(1);
}
console.log(
    `[e2e-import-check] ok — ${libFiles.length} lib modules + ${specFiles.length} specs import cleanly, ` +
        `specFiles list matches, all tracked by git`,
);
