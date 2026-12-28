import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const extensionRoot = fileURLToPath(new URL("../", import.meta.url));
const repoRoot = path.resolve(extensionRoot, "..");
const allowUntracked = process.argv.includes("--allow-untracked");

function walk(directory) {
    const files = [];
    for (const entry of fs.readdirSync(directory, { withFileTypes: true })) {
        const absolute = path.join(directory, entry.name);
        if (entry.isDirectory()) {
            if (directory === extensionRoot && entry.name === "dist") continue;
            files.push(...walk(absolute));
        } else if (entry.isFile()) files.push(absolute);
    }
    return files;
}

function run(command, args) {
    return spawnSync(command, args, { cwd: repoRoot, encoding: "utf8" });
}

function manifestReferences(manifest) {
    const references = [];
    if (manifest.background && manifest.background.service_worker) {
        references.push(manifest.background.service_worker);
    }
    references.push(...(manifest.background && manifest.background.scripts || []));
    for (const script of manifest.content_scripts || []) {
        references.push(...script.js || [], ...script.css || []);
    }
    if (manifest.options_ui) references.push(manifest.options_ui.page);
    if (manifest.action && manifest.action.default_popup) references.push(manifest.action.default_popup);
    for (const value of Object.values(manifest.icons || {})) references.push(value);
    return references;
}

const files = walk(extensionRoot).sort();
assert.ok(files.length > 0, "browser-extension is empty");

for (const file of files) {
    if (!/\.(?:js|mjs|cjs)$/.test(file)) continue;
    const result = run(process.execPath, ["--check", file]);
    assert.equal(result.status, 0, `Syntax check failed for ${file}:\n${result.stderr}`);
}

for (const name of ["manifest.json", "manifest-firefox.json"]) {
    const manifestPath = path.join(extensionRoot, name);
    const manifest = JSON.parse(fs.readFileSync(manifestPath, "utf8"));
    assert.equal(manifest.manifest_version, 3, `${name} must use MV3`);
    for (const reference of manifestReferences(manifest)) {
        assert.ok(fs.existsSync(path.join(extensionRoot, reference)), `${name}: missing ${reference}`);
    }
}

const optionsPath = path.join(extensionRoot, "options.html");
const optionsHTML = fs.readFileSync(optionsPath, "utf8");
for (const match of optionsHTML.matchAll(/(?:src|href)="([^"]+)"/g)) {
    const reference = match[1];
    if (/^(?:https?:|#)/.test(reference)) continue;
    assert.ok(fs.existsSync(path.join(extensionRoot, reference)), `options.html: missing ${reference}`);
}

const untracked = [];
for (const file of files) {
    const relative = path.relative(repoRoot, file);
    const ignored = run("git", ["check-ignore", "--quiet", "--", relative]);
    assert.notEqual(ignored.status, 0, `File is gitignored: ${relative}`);
    assert.ok(ignored.status === 1, `git check-ignore failed for ${relative}: ${ignored.stderr}`);
    if (allowUntracked) continue;
    const tracked = run("git", ["ls-files", "--error-unmatch", "--", relative]);
    if (tracked.status !== 0) untracked.push(relative);
}
assert.deepEqual(untracked, [], `Files not tracked by git (stage them or use --allow-untracked locally):\n${untracked.join("\n")}`);

console.log(`Browser extension checks passed (${files.length} files${allowUntracked ? ", untracked allowed" : ""}).`);
