import {
    createUnvalidIngredientDraft,
    currentIssueType,
    effectiveMetricValidated,
    formatIssueType,
    formatNonMetricUnit,
    hasMetricValue,
    hasNonMetricValue,
    isDraftDirty,
} from "../ingredientReview.js";

describe("ingredient review drafts", () => {
    it("tracks dirtiness and validation state from the original draft", () => {
        const draft = createUnvalidIngredientDraft({
            ingredient_id: 1,
            amount: " 1 ",
            unit: " kg ",
            non_metric_amount: " 2 ",
            non_metric_unit: " cup ",
            metric_validated: false,
        });

        expect(isDraftDirty(draft)).toBe(false);
        expect(hasMetricValue(draft)).toBe(true);
        expect(hasNonMetricValue(draft)).toBe(true);
        expect(effectiveMetricValidated(draft)).toBe(false);
        expect(currentIssueType(draft)).toBe("not_validated");

        draft.metric_validated = true;
        expect(isDraftDirty(draft)).toBe(true);
        expect(effectiveMetricValidated(draft)).toBe(true);
        expect(currentIssueType(draft)).toBe("ok");

        draft.amount = " ";
        expect(currentIssueType(draft)).toBe("missing_metric");
        expect(effectiveMetricValidated(draft)).toBe(false);
    });

    it("does not treat metric validation as effective without both value pairs", () => {
        const draft = createUnvalidIngredientDraft({
            amount: "1",
            unit: "kg",
            metric_validated: true,
        });

        expect(hasMetricValue(draft)).toBe(true);
        expect(hasNonMetricValue(draft)).toBe(false);
        expect(effectiveMetricValidated(draft)).toBe(false);
        expect(currentIssueType(draft)).toBe("ok");
    });
});

describe("ingredient review formatting", () => {
    it("formats units and issue labels", () => {
        expect(formatNonMetricUnit("teaspoon")).toBe("Teaspoon");
        expect(formatNonMetricUnit("tablespoon")).toBe("Tablespoon");
        expect(formatNonMetricUnit("cup")).toBe("Cup");
        expect(formatNonMetricUnit("other")).toBe("");
        expect(formatIssueType("missing_metric")).toBe(
            "Missing metric ingredient values",
        );
        expect(formatIssueType("not_validated")).toBe(
            "Metric conversion not validated",
        );
        expect(formatIssueType("ok")).toBe("Needs review");
    });
});
