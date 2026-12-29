import {
    autoCategoryOptionLabel,
    formatGroceryCategoryLabel,
    formatIngredientCategory,
    formatNonMetricUnit,
    formatNumericAmount,
    formatRatingStars,
    hasText,
    ingredientCategorySelection,
    normalizeGroceryCategory,
    normalizeRating,
    normalizeString,
    parseNumericAmount,
    scaleAmountString,
    setIngredientCategorySelection,
    shouldShowMetricValidatedField,
    sortIngredientsForDisplay,
} from "../ingredientModel.js";

describe("recipe numeric helpers", () => {
    it("normalizes text and parses only positive decimal amounts", () => {
        expect(normalizeString(null)).toBe("");
        expect(normalizeString("  Flour  ")).toBe("Flour");
        expect(hasText("  ")).toBe(false);
        expect(hasText("0")).toBe(true);

        expect(parseNumericAmount("2,5")).toBe(2.5);
        expect(parseNumericAmount(" 3 ")).toBe(3);
        expect(parseNumericAmount("0")).toBeNull();
        expect(parseNumericAmount("-1")).toBeNull();
        expect(parseNumericAmount(".5")).toBeNull();
        expect(parseNumericAmount("1.")).toBeNull();
        expect(parseNumericAmount("many")).toBeNull();
    });

    it("formats amounts with at most six decimal places", () => {
        expect(formatNumericAmount(1.23456789)).toBe("1.234568");
        expect(formatNumericAmount(2)).toBe("2");
        expect(formatNumericAmount(0)).toBe("");
        expect(formatNumericAmount(Number.NaN)).toBe("");
    });

    it("scales numeric amounts and preserves non-numeric input", () => {
        expect(scaleAmountString("200", 2)).toBe("400");
        expect(scaleAmountString("1,5", 2)).toBe("3");
        expect(scaleAmountString(" 200 ", 0)).toBe("200");
        expect(scaleAmountString("a pinch", 2)).toBe("a pinch");
        expect(scaleAmountString("", 2)).toBe("");
    });
});

describe("recipe rating helpers", () => {
    it("clamps and rounds ratings before formatting stars", () => {
        expect(normalizeRating(3.6)).toBe(4);
        expect(normalizeRating(-2)).toBe(0);
        expect(normalizeRating(99)).toBe(10);
        expect(normalizeRating("not-a-number")).toBe(0);
        expect(formatRatingStars(3)).toBe(
            `${"★".repeat(3)}${"☆".repeat(7)}`,
        );
    });
});

describe("grocery category helpers", () => {
    it("normalizes labels and manual/automatic selections", () => {
        expect(normalizeGroceryCategory(" Dairy ")).toBe("dairy");
        expect(normalizeGroceryCategory("unknown")).toBe("");
        expect(formatGroceryCategoryLabel("chilled & deli")).toBe(
            "Chilled & Deli",
        );
        expect(formatGroceryCategoryLabel("unknown")).toBe("Other");

        const automatic = { grocery_category: "dairy" };
        expect(ingredientCategorySelection(automatic)).toBe("__auto__");
        expect(autoCategoryOptionLabel(automatic)).toBe("Auto (Dairy)");
        expect(autoCategoryOptionLabel({})).toBe("Auto");

        setIngredientCategorySelection(automatic, "fruit");
        expect(automatic).toEqual({
            grocery_category: "fruit",
            grocery_category_manual: true,
        });
        expect(ingredientCategorySelection(automatic)).toBe("fruit");
        expect(formatIngredientCategory(automatic)).toBe("Fruit (manual)");

        setIngredientCategorySelection(automatic, "__auto__");
        expect(automatic.grocery_category_manual).toBe(false);
        expect(formatIngredientCategory(automatic)).toBe("Fruit");
        expect(formatIngredientCategory({})).toBe("-");
    });

    it("falls back to the other category for invalid manual selections", () => {
        const ingredient = {};
        setIngredientCategorySelection(ingredient, "invalid");
        expect(ingredient).toEqual({
            grocery_category: "other",
            grocery_category_manual: true,
        });
    });

    it("shows metric validation only when both amount pairs are present", () => {
        const complete = {
            amount: "200",
            unit: "g",
            non_metric_amount: "1",
            non_metric_unit: "cup",
        };
        expect(shouldShowMetricValidatedField(complete)).toBe(true);
        expect(
            shouldShowMetricValidatedField({ ...complete, unit: "" }),
        ).toBe(false);
        expect(
            shouldShowMetricValidatedField({
                ...complete,
                non_metric_amount: "",
            }),
        ).toBe(false);
    });
});

describe("ingredient display helpers", () => {
    const ingredients = [
        { name: "Flour", grocery_category: "other", prepare: "" },
        { name: "Milk", grocery_category: "dairy", prepare: "" },
        { name: "Zucchini", grocery_category: "vegetables", prepare: "" },
        { name: "Butter", grocery_category: "dairy", prepare: "unsalted" },
        { name: "Apple", grocery_category: "fruit", prepare: "" },
        { name: "Butter", grocery_category: "dairy", prepare: "salted" },
    ];

    it("sorts by category, name, and preparation without mutating input", () => {
        const originalOrder = ingredients.map((ingredient) => ingredient.name);
        const sorted = sortIngredientsForDisplay(ingredients, false);

        expect(sorted.map((ingredient) => ingredient.name)).toEqual([
            "Zucchini",
            "Apple",
            "Butter",
            "Butter",
            "Milk",
            "Flour",
        ]);
        expect(
            sorted
                .filter((ingredient) => ingredient.name === "Butter")
                .map((ingredient) => ingredient.prepare),
        ).toEqual(["salted", "unsalted"]);
        expect(ingredients.map((ingredient) => ingredient.name)).toEqual(
            originalOrder,
        );
    });

    it("preserves manual order in a new array", () => {
        const manual = sortIngredientsForDisplay(ingredients, true);
        expect(manual).toEqual(ingredients);
        expect(manual).not.toBe(ingredients);
        expect(sortIngredientsForDisplay(null, false)).toEqual([]);
    });

    it("formats non-metric units and unknown values", () => {
        expect(formatNonMetricUnit("teaspoon")).toBe("Teaspoon");
        expect(formatNonMetricUnit("tablespoon")).toBe("Tablespoon");
        expect(formatNonMetricUnit("cup")).toBe("Cup");
        expect(formatNonMetricUnit("bucket")).toBe("-");
    });
});
