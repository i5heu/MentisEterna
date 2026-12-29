// Pure grocery-list transformations for RecipeOverviewNoteType.vue.

import { normalizeString } from "./shared.js";

const GROCERY_CATEGORY_ORDER = [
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

function normalizeGroceryCategory(value) {
    const normalized = normalizeString(value).toLowerCase();
    return GROCERY_CATEGORY_ORDER.includes(normalized) ? normalized : "other";
}

function groceryCategorySortIndex(category) {
    return GROCERY_CATEGORY_ORDER.indexOf(normalizeGroceryCategory(category));
}

export function formatGroceryCategoryLabel(category) {
    switch (normalizeGroceryCategory(category)) {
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

function compareGroceryItems(left, right) {
    const categoryDiff =
        groceryCategorySortIndex(left?.category) -
        groceryCategorySortIndex(right?.category);
    if (categoryDiff !== 0) return categoryDiff;

    const leftName = normalizeString(left?.name).toLowerCase();
    const rightName = normalizeString(right?.name).toLowerCase();
    if (leftName !== rightName) return leftName.localeCompare(rightName);

    const leftUnit = normalizeString(left?.unit).toLowerCase();
    const rightUnit = normalizeString(right?.unit).toLowerCase();
    if (leftUnit !== rightUnit) return leftUnit.localeCompare(rightUnit);

    return normalizeString(left?.amount)
        .toLowerCase()
        .localeCompare(normalizeString(right?.amount).toLowerCase());
}

export function groupEditableGroceryItems(items) {
    const groups = [];
    let currentGroup = null;
    for (const [index, item] of (Array.isArray(items) ? items : []).entries()) {
        const category = normalizeGroceryCategory(item?.category);
        if (!currentGroup || currentGroup.category !== category) {
            currentGroup = { category, items: [] };
            groups.push(currentGroup);
        }
        currentGroup.items.push({ item, index });
    }
    return groups;
}

export function groupPastListItems(items) {
    const grouped = [];
    let currentGroup = null;
    for (const item of cloneGroceryItems(items).sort(compareGroceryItems)) {
        const category = normalizeGroceryCategory(item?.category);
        if (!currentGroup || currentGroup.category !== category) {
            currentGroup = { category, items: [] };
            grouped.push(currentGroup);
        }
        currentGroup.items.push(item);
    }
    return grouped;
}

export function createEmptyGroceryItem() {
    return {
        category: "other",
        name: "",
        amount: "",
        unit: "",
    };
}

export function cloneGroceryItems(items) {
    return Array.isArray(items)
        ? items.map((item) => ({
              category: normalizeGroceryCategory(item?.category),
              name: item?.name || "",
              amount: item?.amount || "",
              unit: item?.unit || "",
          }))
        : [];
}

export function serializeGroceryItems(items) {
    return JSON.stringify(
        (Array.isArray(items) ? items : [])
            .map((item) => ({
                category: normalizeGroceryCategory(item?.category),
                name: normalizeString(item?.name),
                amount: normalizeString(item?.amount),
                unit: normalizeString(item?.unit),
            }))
            .filter(
                (item) =>
                    item.name !== "" || item.amount !== "" || item.unit !== "",
            ),
    );
}

function parseNumericAmount(value) {
    const trimmed = normalizeString(value);
    if (!/^\d+(?:[.,]\d+)?$/.test(trimmed)) {
        return null;
    }
    const parsed = Number.parseFloat(trimmed.replace(",", "."));
    return Number.isFinite(parsed) ? parsed : null;
}

function formatNumericAmount(value) {
    if (!Number.isFinite(value)) return "";
    return String(Number(value.toFixed(6)));
}

function canonicalMetricAmountPair(amount, unit) {
    const numericAmount = parseNumericAmount(amount);
    const normalizedUnit = normalizeString(unit);
    if (numericAmount == null || normalizedUnit === "") {
        return null;
    }

    switch (normalizedUnit) {
        case "mg":
            return { amount: numericAmount, unit: "mg" };
        case "g":
            return { amount: numericAmount * 1000, unit: "mg" };
        case "kg":
            return { amount: numericAmount * 1000 * 1000, unit: "mg" };
        case "ml":
            return { amount: numericAmount, unit: "ml" };
        case "l":
            return { amount: numericAmount * 1000, unit: "ml" };
        default:
            return null;
    }
}

function normalizeMetricAmountPair(amount, unit) {
    const numericAmount = parseNumericAmount(amount);
    const normalizedUnit = normalizeString(unit);
    if (numericAmount == null || normalizedUnit === "") {
        return {
            amount: normalizeString(amount),
            unit: normalizedUnit,
        };
    }

    switch (normalizedUnit) {
        case "mg":
            if (numericAmount >= 1000 * 1000) {
                return {
                    amount: formatNumericAmount(numericAmount / (1000 * 1000)),
                    unit: "kg",
                };
            }
            if (numericAmount >= 1000) {
                return {
                    amount: formatNumericAmount(numericAmount / 1000),
                    unit: "g",
                };
            }
            return {
                amount: formatNumericAmount(numericAmount),
                unit: "mg",
            };
        case "g":
            if (numericAmount >= 1000) {
                return {
                    amount: formatNumericAmount(numericAmount / 1000),
                    unit: "kg",
                };
            }
            if (numericAmount > 0 && numericAmount < 1) {
                return {
                    amount: formatNumericAmount(numericAmount * 1000),
                    unit: "mg",
                };
            }
            return {
                amount: formatNumericAmount(numericAmount),
                unit: "g",
            };
        case "kg":
            if (numericAmount > 0 && numericAmount < 1) {
                return {
                    amount: formatNumericAmount(numericAmount * 1000),
                    unit: "g",
                };
            }
            return {
                amount: formatNumericAmount(numericAmount),
                unit: "kg",
            };
        case "ml":
            if (numericAmount >= 1000) {
                return {
                    amount: formatNumericAmount(numericAmount / 1000),
                    unit: "l",
                };
            }
            return {
                amount: formatNumericAmount(numericAmount),
                unit: "ml",
            };
        case "l":
            if (numericAmount > 0 && numericAmount < 1) {
                return {
                    amount: formatNumericAmount(numericAmount * 1000),
                    unit: "ml",
                };
            }
            return {
                amount: formatNumericAmount(numericAmount),
                unit: "l",
            };
        default:
            return {
                amount: formatNumericAmount(numericAmount),
                unit: normalizedUnit,
            };
    }
}

function hasMetricIngredientValue(item) {
    return (
        normalizeString(item?.amount) !== "" &&
        normalizeString(item?.unit) !== ""
    );
}

function hasNonMetricIngredientValue(item) {
    return (
        normalizeString(item?.non_metric_amount) !== "" &&
        normalizeString(item?.non_metric_unit) !== ""
    );
}

export function effectivePantryGroceryItem(item) {
    const name = normalizeString(item?.name);
    const metricAmount = normalizeString(item?.amount);
    const metricUnit = normalizeString(item?.unit);
    const nonMetricAmount = normalizeString(item?.non_metric_amount);
    const nonMetricUnit = normalizeString(item?.non_metric_unit);
    const metricValidated = !!item?.metric_validated;
    const category = normalizeGroceryCategory(
        item?.grocery_category || item?.category,
    );

    if (
        hasMetricIngredientValue(item) &&
        (!hasNonMetricIngredientValue(item) || metricValidated)
    ) {
        const normalizedMetric = normalizeMetricAmountPair(
            metricAmount,
            metricUnit,
        );
        return {
            category,
            name,
            amount: normalizedMetric.amount,
            unit: normalizedMetric.unit,
        };
    }

    if (hasNonMetricIngredientValue(item)) {
        return {
            category,
            name,
            amount: nonMetricAmount,
            unit: nonMetricUnit,
        };
    }

    return {
        category,
        name,
        amount: metricAmount,
        unit: metricUnit,
    };
}

function mergeAmountStrings(existingAmount, nextAmount) {
    const left = parseNumericAmount(existingAmount);
    const right = parseNumericAmount(nextAmount);
    if (left != null && right != null) {
        return formatNumericAmount(left + right);
    }

    const existing = normalizeString(existingAmount);
    const next = normalizeString(nextAmount);
    if (existing && next) {
        return `${existing} + ${next}`;
    }
    return next || existing;
}

export function mergeGroceryItems(baseItems, additions) {
    const nextItems = cloneGroceryItems(baseItems);

    for (const rawAddition of additions) {
        const addition = {
            category: normalizeGroceryCategory(rawAddition?.category),
            name: normalizeString(rawAddition?.name),
            amount: normalizeString(rawAddition?.amount),
            unit: normalizeString(rawAddition?.unit),
        };
        if (!addition.name) continue;

        const additionCanonical = canonicalMetricAmountPair(
            addition.amount,
            addition.unit,
        );
        const existingIndex = nextItems.findIndex((item) => {
            const sameCategory =
                normalizeGroceryCategory(item.category) === addition.category;
            if (!sameCategory) return false;

            const sameName =
                normalizeString(item.name).toLowerCase() ===
                addition.name.toLowerCase();
            if (!sameName) return false;

            const sameUnit =
                normalizeString(item.unit).toLowerCase() ===
                addition.unit.toLowerCase();
            if (sameUnit) return true;

            const existingCanonical = canonicalMetricAmountPair(
                item.amount,
                item.unit,
            );
            return (
                additionCanonical != null &&
                existingCanonical != null &&
                additionCanonical.unit === existingCanonical.unit
            );
        });

        if (existingIndex >= 0) {
            const existingItem = nextItems[existingIndex];
            const existingCanonical = canonicalMetricAmountPair(
                existingItem.amount,
                existingItem.unit,
            );
            if (
                additionCanonical != null &&
                existingCanonical != null &&
                additionCanonical.unit === existingCanonical.unit
            ) {
                const normalizedMetric = normalizeMetricAmountPair(
                    formatNumericAmount(
                        existingCanonical.amount + additionCanonical.amount,
                    ),
                    additionCanonical.unit,
                );
                nextItems[existingIndex] = {
                    ...existingItem,
                    category: addition.category,
                    amount: normalizedMetric.amount,
                    unit: normalizedMetric.unit,
                };
            } else {
                nextItems[existingIndex] = {
                    ...existingItem,
                    category: addition.category,
                    amount: mergeAmountStrings(
                        existingItem.amount,
                        addition.amount,
                    ),
                    unit: normalizeString(existingItem.unit) || addition.unit,
                };
            }
            continue;
        }

        nextItems.push(addition);
    }

    return nextItems.sort(compareGroceryItems);
}

export function sanitizeGroceryItemsForSave(items) {
    const sanitized = [];
    for (const item of Array.isArray(items) ? items : []) {
        const normalized = {
            category: normalizeGroceryCategory(item?.category),
            name: normalizeString(item?.name),
            amount: normalizeString(item?.amount),
            unit: normalizeString(item?.unit),
        };
        if (!normalized.name) {
            if (!normalized.amount && !normalized.unit) continue;
            throw new Error("Each grocery list item needs a name.");
        }
        sanitized.push(normalized);
    }
    return sanitized.sort(compareGroceryItems);
}

export function pantryIngredientSelectionKey(item, index) {
    if (item?.id != null && item.id !== "") {
        return `id:${item.id}`;
    }
    return `idx:${index}:${normalizeString(item?.name)}`;
}

export function formatGroceryItemLine(item) {
    const effectiveItem = effectivePantryGroceryItem(item);
    const amount = normalizeString(effectiveItem.amount);
    const unit = normalizeString(effectiveItem.unit);
    if (amount && unit) return `${amount} ${unit}`;
    return amount || unit || "No amount set";
}
