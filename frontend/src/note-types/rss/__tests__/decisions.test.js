import {
    decisionRows,
    judgeChipLabel,
    judgeChipTitle,
    scoringSummary,
} from "../decisions.js";

// Display formatting for the Jev judge data (docs/RSSReader.md §15): the
// judge chip, the get_item decisions rows, and the read-only settings
// scoring line. Pure functions — node env, no DOM.

describe("judgeChipLabel", () => {
    it("is empty when the item carries no evaluation", () => {
        expect(judgeChipLabel(null)).toBe("");
        expect(judgeChipLabel({})).toBe("");
        expect(judgeChipLabel({ evaluated: false, judge: "jev" })).toBe("");
    });

    it("labels the chat-LLM path plainly", () => {
        expect(judgeChipLabel({ evaluated: true, judge: "llm", confidence: 1 })).toBe("llm");
    });

    it("falls back to llm when the judge field is absent (legacy rows)", () => {
        expect(judgeChipLabel({ evaluated: true })).toBe("llm");
    });

    it("appends the confidence as a percentage on the jev path", () => {
        expect(judgeChipLabel({ evaluated: true, judge: "jev", confidence: 0.6 })).toBe("jev · 60%");
        expect(judgeChipLabel({ evaluated: true, judge: "jev", confidence: 1 })).toBe("jev · 100%");
        expect(judgeChipLabel({ evaluated: true, judge: "jev", confidence: 0.927 })).toBe("jev · 93%");
    });

    it("labels jev without a percentage when the confidence is unusable", () => {
        expect(judgeChipLabel({ evaluated: true, judge: "jev" })).toBe("jev");
        expect(judgeChipLabel({ evaluated: true, judge: "jev", confidence: "x" })).toBe("jev");
    });
});

describe("judgeChipTitle", () => {
    it("explains the jev path including the confidence semantics", () => {
        const title = judgeChipTitle({ judge: "jev" });
        expect(title).toContain("Jev decision model");
        expect(title).toContain("minimum answer confidence");
    });

    it("explains the llm path", () => {
        expect(judgeChipTitle({ judge: "llm" })).toContain("chat LLM");
        expect(judgeChipTitle(null)).toContain("chat LLM");
    });
});

describe("decisionRows", () => {
    it("yields no rows when decisions are absent (llm-judged items)", () => {
        expect(decisionRows(undefined)).toEqual([]);
        expect(decisionRows(null)).toEqual([]);
        expect(decisionRows({})).toEqual([]);
        expect(decisionRows("nope")).toEqual([]);
    });

    it("summarizes the documented answer shapes", () => {
        const rows = decisionRows({
            significance: {
                type: "score",
                score: 3.75,
                probabilities: { "0": 0.25, "5": 0.75 },
                confidence: 0.8,
            },
            negativity: { type: "noul", noul: 0.4 },
            affected_now_direct: {
                type: "choice",
                choice: "millions",
                probabilities: { millions: 1.0 },
                confidence: 0.9,
            },
            tag_cloud: { type: "noul", noul: 0.9 },
        });
        expect(rows).toEqual([
            {
                id: "significance",
                text: 'expected 3.75 · top level "5" (75%) · confidence 80%',
            },
            { id: "negativity", text: "p = 40%" },
            { id: "affected_now_direct", text: "millions (100%) · confidence 90%" },
            { id: "tag_cloud", text: "p = 90%" },
        ]);
    });

    it("trims trailing zeros from expected scores", () => {
        expect(
            decisionRows({ significance: { type: "score", score: 4 } }),
        ).toEqual([{ id: "significance", text: "expected 4" }]);
        expect(
            decisionRows({ significance: { type: "score", score: 3.5 } }),
        ).toEqual([{ id: "significance", text: "expected 3.5" }]);
    });

    it("omits the top level when a score answer carries no probabilities", () => {
        expect(
            decisionRows({
                significance: { type: "score", score: 3.75, confidence: 0.8 },
            }),
        ).toEqual([{ id: "significance", text: "expected 3.75 · confidence 80%" }]);
    });

    it("picks the highest-probability level, ties keep the first key", () => {
        expect(
            decisionRows({
                significance: {
                    type: "score",
                    score: 1,
                    probabilities: { "0": 0.5, "5": 0.5 },
                },
            })[0].text,
        ).toContain('top level "0" (50%)');
        expect(
            decisionRows({
                significance: {
                    type: "score",
                    score: 1,
                    probabilities: { "0": 0.1, "5": 0.9 },
                },
            })[0].text,
        ).toContain('top level "5" (90%)');
    });

    it("renders a choice without probabilities as the bare label", () => {
        expect(
            decisionRows({ affected_now_direct: { type: "choice", choice: "millions" } }),
        ).toEqual([{ id: "affected_now_direct", text: "millions" }]);
    });

    it("renders non-object answers verbatim (the truncated size-cap marker)", () => {
        expect(
            decisionRows({ truncated: "decisions exceeded the size cap" }),
        ).toEqual([{ id: "truncated", text: "decisions exceeded the size cap" }]);
    });

    it("drops answers without renderable fields", () => {
        expect(
            decisionRows({
                negativity: { type: "noul" },
                significance: { type: "score" },
                affected_now_direct: { type: "choice" },
                mystery: { type: "future-type", value: 1 },
                empty: null,
            }),
        ).toEqual([]);
    });
});

describe("scoringSummary", () => {
    it("is null when the view carries no scoring block", () => {
        expect(scoringSummary(undefined)).toBeNull();
        expect(scoringSummary(null)).toBeNull();
    });

    it("renders the effective + requested judge, formula, and Jev endpoint", () => {
        expect(
            scoringSummary({
                judge: "jev",
                judge_requested: "jev",
                formula: "10*sig",
                custom: true,
                weights: { significance: 0.5, relevance: 0.25, positivity: 0.15, humans: 0.1 },
                jev: {
                    configured: true,
                    key_set: true,
                    model: "jev-1.16.0",
                    base_url: "https://api.typesafe.ai",
                },
            }),
        ).toEqual({
            judge: "jev",
            requested: "jev",
            formula: "10*sig",
            custom: true,
            jev: "jev-1.16.0 @ https://api.typesafe.ai",
            warning: "",
        });
    });

    it("renders a configured Jev without a base_url as the bare model", () => {
        const s = scoringSummary({
            judge: "jev",
            judge_requested: "auto",
            formula: "10*(0.5*sig)",
            jev: { configured: true, model: "jev-1.16.0" },
        });
        expect(s.jev).toBe("jev-1.16.0");
        expect(s.requested).toBe("auto");
    });

    it("surfaces the resolution warning separately from the line", () => {
        const s = scoringSummary({
            judge: "llm",
            judge_requested: "jev",
            formula: "10*(0.5*sig)",
            jev: {
                configured: false,
                warning: "judge: jev requested but no Jev client resolves — the LLM classifier is used",
            },
        });
        expect(s.jev).toBe("");
        expect(s.warning).toContain("no Jev client resolves");
        expect(s.judge).toBe("llm");
    });

    it("applies defensive defaults for a bare scoring object", () => {
        expect(scoringSummary({})).toEqual({
            judge: "llm",
            requested: "auto",
            formula: "default",
            custom: false,
            jev: "",
            warning: "",
        });
    });
});
