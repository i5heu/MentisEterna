import {
    filterTypeOptions,
    moveHighlight,
    selectedIndex,
} from "../components/noteTypePicker.js";

const OPTIONS = [
    { value: "standard", label: "Standard Note" },
    { value: "recipe_overview", label: "Recipe Overview" },
    { value: "recipe", label: "Recipe" },
    { value: "task", label: "Task" },
    { value: "rss", label: "RSS Reader" },
    { value: "llm_inferencer", label: "LLM Inferencer" },
];

const labels = (options) => options.map((o) => o.label);

describe("filterTypeOptions", () => {
    test("empty query returns all options in registry order", () => {
        expect(filterTypeOptions(OPTIONS, "")).toEqual(OPTIONS);
    });

    test("whitespace-only query returns all options", () => {
        expect(labels(filterTypeOptions(OPTIONS, "   "))).toEqual(labels(OPTIONS));
    });

    test("matches labels case-insensitively", () => {
        expect(labels(filterTypeOptions(OPTIONS, "RECIPE"))).toEqual([
            "Recipe",
            "Recipe Overview",
        ]);
    });

    test("matches the value when the label does not contain the query", () => {
        // "recipe_overview" (underscore) is not a substring of the label
        // "Recipe Overview" (space) — only the value matches.
        expect(labels(filterTypeOptions(OPTIONS, "recipe_overview"))).toEqual([
            "Recipe Overview",
        ]);
    });

    test("ranks exact label before prefix before substring", () => {
        // "Recipe" is an exact label match, "Recipe Overview" a prefix match.
        expect(labels(filterTypeOptions(OPTIONS, "recipe"))).toEqual([
            "Recipe",
            "Recipe Overview",
        ]);
        // "task" is a prefix of "Task"; no exact match exists here.
        expect(labels(filterTypeOptions(OPTIONS, "task"))).toEqual(["Task"]);
    });

    test("ranks label matches before value-only matches", () => {
        const options = [
            { value: "zzz_task", label: "Something" },
            { value: "task", label: "Task" },
        ];
        expect(labels(filterTypeOptions(options, "task"))).toEqual([
            "Task",
            "Something",
        ]);
    });

    test("keeps registry order within one tier", () => {
        const options = [
            { value: "b", label: "Beta" },
            { value: "a", label: "Alpha" },
            { value: "c", label: "Alpine" },
        ];
        expect(labels(filterTypeOptions(options, "alp"))).toEqual([
            "Alpha",
            "Alpine",
        ]);
    });

    test("returns an empty array when nothing matches", () => {
        expect(filterTypeOptions(OPTIONS, "zzzznope")).toEqual([]);
    });

    test("trims surrounding whitespace from the query", () => {
        expect(labels(filterTypeOptions(OPTIONS, "  task  "))).toEqual(["Task"]);
    });
});

describe("selectedIndex", () => {
    test("finds the index of the current value", () => {
        expect(selectedIndex(OPTIONS, "recipe")).toBe(2);
    });

    test("returns -1 for unknown or empty values", () => {
        expect(selectedIndex(OPTIONS, "nope")).toBe(-1);
        expect(selectedIndex(OPTIONS, "")).toBe(-1);
    });
});

describe("moveHighlight", () => {
    test("moves down and up within bounds", () => {
        expect(moveHighlight(0, 1, 5)).toBe(1);
        expect(moveHighlight(3, -1, 5)).toBe(2);
    });

    test("clamps at the last option", () => {
        expect(moveHighlight(4, 1, 5)).toBe(4);
    });

    test("clamps at the first option", () => {
        expect(moveHighlight(0, -1, 5)).toBe(0);
    });

    test("enters at the first option from no highlight (ArrowDown)", () => {
        expect(moveHighlight(-1, 1, 5)).toBe(0);
    });

    test("enters at the last option from no highlight (ArrowUp)", () => {
        expect(moveHighlight(-1, -1, 5)).toBe(4);
    });

    test("returns -1 for an empty list", () => {
        expect(moveHighlight(0, 1, 0)).toBe(-1);
        expect(moveHighlight(-1, -1, 0)).toBe(-1);
    });
});
