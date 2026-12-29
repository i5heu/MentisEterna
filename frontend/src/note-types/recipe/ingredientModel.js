// Pure recipe ingredient normalization, sorting, scaling, and formatting helpers.

export const GROCERY_CATEGORY_OPTIONS = [
    "vegetables",
    "fruit",
    "meat",
    "dairy",
    "fish",
    "chilled & deli",
    "frozen",
    "spices",
    "beverages",
    "household",
    "other",
];

const GROCERY_CATEGORY_SORT_INDEX = Object.fromEntries(
    GROCERY_CATEGORY_OPTIONS.map((category, index) => [category, index]),
);

export function hasText(value) {
    return String(value ?? "").trim() !== "";
}

export function normalizeString(value) {
    if (value == null) return "";
    return String(value).trim();
}

export function parseNumericAmount(value) {
    const trimmed = normalizeString(value);
    if (!/^\d+(?:[.,]\d+)?$/.test(trimmed)) {
        return null;
    }
    const parsed = Number.parseFloat(trimmed.replace(",", "."));
    return Number.isFinite(parsed) && parsed > 0 ? parsed : null;
}

export function formatNumericAmount(value) {
    if (!Number.isFinite(value) || value <= 0) return "";
    return String(Number(value.toFixed(6)));
}

export function normalizeRating(value) {
    const num = Number(value);
    if (!Number.isFinite(num)) return 0;
    return Math.max(0, Math.min(10, Math.round(num)));
}

export function normalizeGroceryCategory(value) {
    const normalized = normalizeString(value).toLowerCase();
    return GROCERY_CATEGORY_OPTIONS.includes(normalized) ? normalized : "";
}

export function ingredientCategorySortIndex(category) {
    return (
        GROCERY_CATEGORY_SORT_INDEX[
            normalizeGroceryCategory(category) || "other"
        ] ?? GROCERY_CATEGORY_SORT_INDEX.other
    );
}

export function sortIngredientsForDisplay(ingredients, manual) {
    const rows = Array.isArray(ingredients) ? [...ingredients] : [];
    if (manual) return rows;
    return rows.sort((left, right) => {
        const categoryDiff =
            ingredientCategorySortIndex(left?.grocery_category) -
            ingredientCategorySortIndex(right?.grocery_category);
        if (categoryDiff !== 0) return categoryDiff;

        const leftName = normalizeString(left?.name).toLowerCase();
        const rightName = normalizeString(right?.name).toLowerCase();
        if (leftName !== rightName) {
            return leftName.localeCompare(rightName);
        }

        return normalizeString(left?.prepare)
            .toLowerCase()
            .localeCompare(normalizeString(right?.prepare).toLowerCase());
    });
}

export function formatGroceryCategoryLabel(category) {
    switch (normalizeGroceryCategory(category) || "other") {
        case "vegetables":
            return "Vegetables";
        case "fruit":
            return "Fruit";
        case "meat":
            return "Meat";
        case "dairy":
            return "Dairy";
        case "fish":
            return "Fish";
        case "chilled & deli":
            return "Chilled & Deli";
        case "frozen":
            return "Frozen";
        case "spices":
            return "Spices";
        case "beverages":
            return "Beverages";
        case "household":
            return "Household";
        default:
            return "Other";
    }
}

export function shouldShowMetricValidatedField(ingredient) {
    return (
        hasText(ingredient?.amount) &&
        hasText(ingredient?.unit) &&
        hasText(ingredient?.non_metric_amount) &&
        hasText(ingredient?.non_metric_unit)
    );
}

export function ingredientCategorySelection(ingredient) {
    return ingredient?.grocery_category_manual
        ? normalizeGroceryCategory(ingredient?.grocery_category) || "other"
        : "__auto__";
}

export function autoCategoryOptionLabel(ingredient) {
    const autoCategory = normalizeGroceryCategory(ingredient?.grocery_category);
    if (autoCategory) {
        return `Auto (${formatGroceryCategoryLabel(autoCategory)})`;
    }
    return "Auto";
}

export function setIngredientCategorySelection(ingredient, value) {
    if (value === "__auto__") {
        ingredient.grocery_category_manual = false;
        return;
    }
    ingredient.grocery_category = normalizeGroceryCategory(value) || "other";
    ingredient.grocery_category_manual = true;
}

export function formatIngredientCategory(ingredient) {
    const category = normalizeGroceryCategory(ingredient?.grocery_category);
    if (!category) return "-";
    const suffix = ingredient?.grocery_category_manual ? " (manual)" : "";
    return `${formatGroceryCategoryLabel(category)}${suffix}`;
}

export function formatNonMetricUnit(unit) {
    switch (unit) {
        case "teaspoon":
            return "Teaspoon";
        case "tablespoon":
            return "Tablespoon";
        case "cup":
            return "Cup";
        default:
            return "-";
    }
}

export function formatRatingStars(rating) {
    const safeRating = normalizeRating(rating);
    return "★".repeat(safeRating) + "☆".repeat(10 - safeRating);
}

export function scaleAmountString(amount, factor) {
    const trimmed = normalizeString(amount);
    if (!trimmed) return "";
    if (!Number.isFinite(factor) || factor <= 0) return trimmed;
    const numeric = parseNumericAmount(trimmed);
    if (numeric == null) return trimmed;
    return formatNumericAmount(numeric * factor);
}
