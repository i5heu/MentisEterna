import js from "@eslint/js";
import pluginVue from "eslint-plugin-vue";
import globals from "globals";

// Flat ESLint config for the Vue 3 + Vite frontend.
//
// Philosophy: bug-catching rules only. The vue "recommended" tier's template
// layout rules (html-indent, max-attributes-per-line, self-closing, …) fight
// this repo's established 4-space template style and produce thousands of
// pure-format findings, so only the essential tier plus hand-picked
// robustness rules are enabled. The bar: zero findings on `npm run lint`.
export default [
    {
        ignores: ["node_modules/", "dist/", "coverage/"],
    },
    js.configs.recommended,
    ...pluginVue.configs["flat/essential"],
    {
        files: ["src/**/*.{js,vue}"],
        languageOptions: {
            ecmaVersion: 2022,
            sourceType: "module",
            globals: { ...globals.browser },
        },
        rules: {
            // Underscore prefix marks intentionally-unused params/catch
            // bindings (existing repo convention, e.g. (raw, _note)).
            "no-unused-vars": [
                "error",
                {
                    argsIgnorePattern: "^_",
                    caughtErrorsIgnorePattern: "^_",
                    varsIgnorePattern: "^_",
                },
            ],
            // Markdown rendering uses v-html on sanitized, app-generated
            // HTML (see views/noteMarkdown.js) — intentional.
            "vue/no-v-html": "off",
            // Props without defaults are sometimes intentionally undefined;
            // adding defaults would change behavior in Vue 3.
            "vue/require-default-prop": "off",
            // Declare emitted events so typos surface at lint time.
            "vue/require-explicit-emits": "error",
        },
    },
    {
        // Jest suites (node env, no DOM per repo convention).
        files: ["src/__tests__/**/*.js", "src/**/__tests__/**/*.js"],
        languageOptions: {
            ecmaVersion: 2022,
            sourceType: "module",
            globals: { ...globals.node, ...globals.jest },
        },
    },
    {
        // CommonJS config files.
        files: ["*.cjs"],
        languageOptions: {
            ecmaVersion: 2022,
            sourceType: "commonjs",
            globals: { ...globals.node },
        },
    },
    {
        // Node-flavored ESM: vite/jest configs and build scripts.
        files: ["*.config.js", "scripts/**/*.mjs"],
        languageOptions: {
            ecmaVersion: 2022,
            sourceType: "module",
            globals: { ...globals.node },
        },
    },
    {
        // The E2E harness runs in Node but its page.evaluate() callbacks
        // execute in the browser — it needs both global sets.
        files: ["scripts/e2e-verify.mjs", "scripts/e2e-run.mjs", "scripts/e2e/**/*.mjs"],
        languageOptions: {
            ecmaVersion: 2022,
            sourceType: "module",
            globals: { ...globals.node, ...globals.browser },
        },
    },
    {
        // The service worker runs in a ServiceWorkerGlobalScope.
        files: ["public/sw.js"],
        languageOptions: {
            ecmaVersion: 2022,
            globals: { ...globals.serviceworker },
        },
    },
];
