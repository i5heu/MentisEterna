// Pure draft and formatting helpers for ingredient review.

import { normalizeString } from "./shared.js";

export function formatNonMetricUnit(unit) {
    switch (unit) {
        case "teaspoon":
            return "Teaspoon";
        case "tablespoon":
            return "Tablespoon";
        case "cup":
            return "Cup";
        default:
            return "";
    }
}

export function formatIssueType(issueType) {
    switch (issueType) {
        case "missing_metric":
            return "Missing metric ingredient values";
        case "not_validated":
            return "Metric conversion not validated";
        default:
            return "Needs review";
    }
}

export function createUnvalidIngredientDraft(item) {
    const draft = {
        ...item,
        amount: item.amount || "",
        unit: item.unit || "",
        non_metric_amount: item.non_metric_amount || "",
        non_metric_unit: item.non_metric_unit || "",
        metric_validated: !!item.metric_validated,
    };
    draft._original = serializeUnvalidIngredientDraft(draft);
    return draft;
}

export function hasMetricValue(draft) {
    return (
        normalizeString(draft.amount) !== "" &&
        normalizeString(draft.unit) !== ""
    );
}

export function hasNonMetricValue(draft) {
    return (
        normalizeString(draft.non_metric_amount) !== "" &&
        normalizeString(draft.non_metric_unit) !== ""
    );
}

export function effectiveMetricValidated(draft) {
    return hasMetricValue(draft) && hasNonMetricValue(draft)
        ? !!draft.metric_validated
        : false;
}

export function currentIssueType(draft) {
    if (!hasMetricValue(draft)) return "missing_metric";
    if (hasNonMetricValue(draft) && !effectiveMetricValidated(draft)) {
        return "not_validated";
    }
    return "ok";
}

function serializeUnvalidIngredientDraft(draft) {
    return JSON.stringify({
        amount: normalizeString(draft.amount),
        unit: normalizeString(draft.unit),
        non_metric_amount: normalizeString(draft.non_metric_amount),
        non_metric_unit: normalizeString(draft.non_metric_unit),
        metric_validated: effectiveMetricValidated(draft),
    });
}

export function isDraftDirty(draft) {
    return serializeUnvalidIngredientDraft(draft) !== draft._original;
}
