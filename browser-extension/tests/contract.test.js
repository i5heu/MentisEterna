"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const shared = require("../src/shared.js");

const fixture = JSON.parse(fs.readFileSync(
    path.join(__dirname, "../../internal/server/testdata/web_clip_contract.json"),
    "utf8",
));

test("JavaScript and Go normalization limits share one golden contract", () => {
    assert.equal(shared.MAX_URL_LENGTH, fixture.limits.url);
    assert.equal(shared.MAX_TITLE_LENGTH, fixture.limits.title);
    assert.equal(shared.MAX_CONTENT_LENGTH, fixture.limits.content);
});

test("JavaScript payloads match the golden cases consumed by the Go handler tests", () => {
    for (const [name, example] of Object.entries(fixture.cases)) {
        const payload = shared.buildWebClipPayload(example.clip, example.settings);
        assert.deepEqual(payload, example.payload, name);
    }
});
