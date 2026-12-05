import {
    digestSections,
    evaluationHumansLine,
    filterItems,
    formatEval,
    formatMillions,
    formatPoints,
    headline,
    publishedLabel,
    sortItems,
    summaryEligible,
} from "../timeline.js";

const item = (over = {}) => ({
    id: 1,
    state: "new",
    feed_id: 1,
    points: 0,
    published_at: "2026-01-01T00:00:00Z",
    ...over,
});

describe("filterItems", () => {
    const items = [
        item({ id: 1, state: "new", feed_id: 1 }),
        item({ id: 2, state: "read", feed_id: 2 }),
        item({ id: 3, state: "rejected", feed_id: 1 }),
    ];

    test("no filters keeps everything", () => {
        expect(filterItems(items)).toHaveLength(3);
    });

    test("state filter matches exactly", () => {
        expect(filterItems(items, { state: "read" }).map((i) => i.id)).toEqual([2]);
    });

    test("feed filter matches exactly; 0 means no filter", () => {
        expect(filterItems(items, { feedId: 1 }).map((i) => i.id)).toEqual([1, 3]);
        expect(filterItems(items, { feedId: 0 })).toHaveLength(3);
    });

    test("combined filters intersect", () => {
        expect(filterItems(items, { state: "new", feedId: 2 })).toEqual([]);
        expect(filterItems(items, { state: "new", feedId: 1 }).map((i) => i.id)).toEqual([1]);
    });

    test("non-array input yields []", () => {
        expect(filterItems(undefined)).toEqual([]);
        expect(filterItems(null)).toEqual([]);
    });
});

describe("sortItems", () => {
    const byDate = [
        item({ id: 1, published_at: "2026-03-01T00:00:00Z", points: 2, state: "read" }),
        item({ id: 2, published_at: "2026-02-01T00:00:00Z", points: 8 }),
        item({ id: 3, published_at: "2026-01-01T00:00:00Z", points: 5 }),
    ];

    test("unread mode: unread first, then points, then newest", () => {
        expect(sortItems(byDate, "unread").map((i) => i.id)).toEqual([2, 3, 1]);
    });

    test("score mode: points desc, then newest", () => {
        expect(sortItems(byDate, "score").map((i) => i.id)).toEqual([2, 3, 1]);
        const tie = [
            item({ id: 1, points: 5, published_at: "2026-01-01T00:00:00Z" }),
            item({ id: 2, points: 5, published_at: "2026-02-01T00:00:00Z" }),
        ];
        expect(sortItems(tie, "score").map((i) => i.id)).toEqual([2, 1]);
    });

    test("old mode reverses the backend order", () => {
        expect(sortItems(byDate, "old").map((i) => i.id)).toEqual([3, 2, 1]);
    });

    test("new/unknown modes keep the backend order; default is unread", () => {
        expect(sortItems(byDate, "new").map((i) => i.id)).toEqual([1, 2, 3]);
        expect(sortItems(byDate, "something-else").map((i) => i.id)).toEqual([1, 2, 3]);
        // no mode argument = the component's default "unread" ordering
        expect(sortItems(byDate).map((i) => i.id)).toEqual([2, 3, 1]);
    });

    test("input array is never mutated", () => {
        const input = [byDate[0], byDate[1], byDate[2]];
        sortItems(input, "old");
        expect(input.map((i) => i.id)).toEqual([1, 2, 3]);
    });

    test("unread ranking uses points as tiebreak within both groups", () => {
        const mixed = [
            item({ id: 1, state: "read", points: 9 }),
            item({ id: 2, state: "new", points: 1 }),
        ];
        expect(sortItems(mixed, "unread").map((i) => i.id)).toEqual([2, 1]);
    });
});

describe("publishedLabel", () => {
    test("empty input yields empty string", () => {
        expect(publishedLabel(undefined)).toBe("");
        expect(publishedLabel("")).toBe("");
    });

    test("unparsable input is returned verbatim", () => {
        expect(publishedLabel("not a date")).toBe("not a date");
    });

    test("parsable input yields a locale date", () => {
        const label = publishedLabel("2026-03-12T10:00:00Z");
        expect(label).toMatch(/2026/);
        expect(label).not.toBe("2026-03-12T10:00:00Z");
    });
});

describe("formatPoints / formatEval", () => {
    test("points render with one decimal, missing as 0.0", () => {
        expect(formatPoints({ points: 7 })).toBe("7.0");
        expect(formatPoints({})).toBe("0.0");
        expect(formatPoints(undefined)).toBe("0.0");
    });

    test("eval fields render with two decimals", () => {
        expect(formatEval({ negativity: 0.5 }, "negativity")).toBe("0.50");
        expect(formatEval({}, "significance")).toBe("0.00");
    });
});

describe("formatMillions", () => {
    test("small values verbatim with M suffix", () => {
        expect(formatMillions(3)).toBe("3M");
        expect(formatMillions(0)).toBe("0M");
        expect(formatMillions("12")).toBe("12M");
    });

    test("thousands render as B with one decimal", () => {
        expect(formatMillions(1500)).toBe("1.5B");
    });

    test("ten thousand and up drop the decimal", () => {
        expect(formatMillions(12000)).toBe("12B");
    });

    test("non-numeric input is treated as 0", () => {
        expect(formatMillions(undefined)).toBe("0M");
        expect(formatMillions("abc")).toBe("0M");
    });
});

describe("evaluationHumansLine", () => {
    test("empty for missing or unevaluated meta", () => {
        expect(evaluationHumansLine(undefined)).toBe("");
        expect(evaluationHumansLine({ evaluated: false })).toBe("");
    });

    test("empty when all four estimates are zero", () => {
        expect(evaluationHumansLine({ evaluated: true })).toBe("");
        expect(
            evaluationHumansLine({
                evaluated: true,
                affected_now_direct: 0,
                affected_now_indirect: 0,
                affected_future_direct: 0,
                affected_future_indirect: 0,
            }),
        ).toBe("");
    });

    test("renders the full now/future direct/indirect line", () => {
        expect(
            evaluationHumansLine({
                evaluated: true,
                affected_now_direct: 2,
                affected_now_indirect: 1500,
                affected_future_direct: 0,
                affected_future_indirect: 3,
            }),
        ).toBe(
            "Humans affected: now 2M direct / 1.5B indirect · future 0M direct / 3M indirect",
        );
    });
});

describe("digestSections", () => {
    test("no summary yields []", () => {
        expect(digestSections(undefined)).toEqual([]);
        expect(digestSections(null)).toEqual([]);
    });

    test("empty sections are dropped, order preserved", () => {
        expect(
            digestSections({
                what_changed: ["A changed"],
                why: [],
                implications: ["B implied"],
            }),
        ).toEqual([
            { title: "What has changed in reality?", lines: ["A changed"] },
            { title: "What are the new implications?", lines: ["B implied"] },
        ]);
    });

    test("all sections present keep canonical titles", () => {
        const sections = digestSections({
            what_changed: ["a"],
            why: ["b"],
            implications: ["c"],
        });
        expect(sections.map((s) => s.title)).toEqual([
            "What has changed in reality?",
            "Why has reality changed?",
            "What are the new implications?",
        ]);
    });
});

describe("headline", () => {
    test("generated factual title wins", () => {
        expect(
            headline({
                title: "You won't BELIEVE this!!!",
                structured_summary: { title: "Commission fines three airlines" },
            }),
        ).toBe("Commission fines three airlines");
    });

    test("falls back to the feed title without one", () => {
        expect(headline({ title: "Feed title", structured_summary: { what_changed: ["F: a"] } })).toBe("Feed title");
        expect(headline({ title: "Feed title", structured_summary: null })).toBe("Feed title");
        expect(headline({})).toBe("");
    });
});

describe("summaryEligible", () => {
    const it = (over = {}) => ({
        classify_status: "done",
        evaluated: true,
        points: 6,
        ...over,
    });

    test("gate 0 or absent disables the gate", () => {
        expect(summaryEligible(it({ classify_status: "pending" }), 0)).toBe(true);
        expect(summaryEligible({ classify_status: "pending" }, undefined)).toBe(true);
    });

    test("classified above the bar is eligible", () => {
        expect(summaryEligible(it({ points: 5 }), 5)).toBe(true);
        expect(summaryEligible(it({ points: 6.2 }), 5)).toBe(true);
    });

    test("below the bar is not", () => {
        expect(summaryEligible(it({ points: 4.9 }), 5)).toBe(false);
        expect(summaryEligible(it({ points: 0 }), 5)).toBe(false);
    });

    test("unfinished classification has no relevance decision yet", () => {
        expect(summaryEligible(it({ classify_status: "pending" }), 5)).toBe(false);
        expect(summaryEligible(it({ classify_status: "queued" }), 5)).toBe(false);
        expect(summaryEligible(it({ classify_status: "error" }), 5)).toBe(false);
    });

    test("legacy unevaluated rows are exempt (mirrors min_points)", () => {
        expect(summaryEligible(it({ evaluated: false, points: 0 }), 5)).toBe(true);
    });
});
