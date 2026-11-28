// Binding audit: compile an SFC's template with the script-setup binding
// metadata and report identifiers that fall back to _ctx.* (unresolved —
// these would silently break at runtime). Vue does not fail the build on
// them, so we check explicitly.
// Usage: node scripts/audit-vue-bindings.mjs <file.vue> [file2.vue ...]
const { parse, compileScript, compileTemplate } = await import(
    "@vue/compiler-sfc"
);
import { readFileSync } from "node:fs";

const whitelist = new Set([
    // template globals
    "$event", "$refs", "$props", "$attrs", "$slots", "$el", "$emit",
]);

let failures = 0;
for (const file of process.argv.slice(2)) {
    const source = readFileSync(file, "utf-8");
    const { descriptor, errors } = parse(source, { filename: file });
    if (errors.length) {
        console.log(`✗ ${file}: SFC parse errors:`);
        for (const e of errors) console.log(`    ${e.message}`);
        failures++;
        continue;
    }
    let bindingMetadata = {};
    try {
        const script = compileScript(descriptor, { id: "audit" });
        bindingMetadata = script.bindings;
    } catch (e) {
        console.log(`✗ ${file}: script compile error: ${e.message}`);
        failures++;
        continue;
    }
    if (!descriptor.template) {
        console.log(`- ${file}: no template, skipped`);
        continue;
    }
    const result = compileTemplate({
        id: "audit",
        filename: file,
        source: descriptor.template.content,
        compilerOptions: { bindingMetadata, mode: "module" },
    });
    if (result.errors.length) {
        console.log(`✗ ${file}: template compile errors:`);
        for (const e of result.errors) console.log(`    ${e.message ?? e}`);
        failures++;
        continue;
    }
    // Any _ctx.<identifier> left in the generated render code = unresolved
    // binding (excluding function-call syntax _ctx.foo() which is the same
    // problem) and known template globals.
    const unresolved = new Set();
    const re = /_ctx\.([A-Za-z_$][\w$]*)/g;
    let m;
    while ((m = re.exec(result.code))) {
        if (!whitelist.has(m[1])) unresolved.add(m[1]);
    }
    if (unresolved.size) {
        console.log(`✗ ${file}: unresolved template bindings: ${[...unresolved].join(", ")}`);
        failures++;
    } else {
        console.log(`✓ ${file}: all template bindings resolve`);
    }
}
process.exit(failures ? 1 : 0);
