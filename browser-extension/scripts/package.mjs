import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const extensionRoot = fileURLToPath(new URL("../", import.meta.url));
const distRoot = path.join(extensionRoot, "dist");
const sourceRoot = path.join(extensionRoot, "src");
const commonFiles = ["options.html", "options.css", "options.js"];
const sourceFiles = fs.readdirSync(sourceRoot)
    .filter((name) => name.endsWith(".js"))
    .sort();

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
    return references;
}

fs.rmSync(distRoot, { recursive: true, force: true });
for (const target of ["chrome", "firefox"]) {
    const targetRoot = path.join(distRoot, target);
    fs.mkdirSync(path.join(targetRoot, "src"), { recursive: true });
    for (const name of sourceFiles) {
        fs.copyFileSync(path.join(sourceRoot, name), path.join(targetRoot, "src", name));
    }
    for (const name of commonFiles) {
        fs.copyFileSync(path.join(extensionRoot, name), path.join(targetRoot, name));
    }
    const manifestSource = target === "chrome" ? "manifest.json" : "manifest-firefox.json";
    fs.copyFileSync(
        path.join(extensionRoot, manifestSource),
        path.join(targetRoot, "manifest.json"),
    );

    const manifest = JSON.parse(fs.readFileSync(path.join(targetRoot, "manifest.json"), "utf8"));
    for (const reference of manifestReferences(manifest)) {
        assert.ok(fs.existsSync(path.join(targetRoot, reference)), `${target}: missing ${reference}`);
    }
    console.log(`Packed ${target}: ${path.join(targetRoot, "manifest.json")}`);
}
