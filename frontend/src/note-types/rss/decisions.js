// Pure display formatting for the Jev judge data (docs/RSSReader.md §15) —
// the timeline.js pattern: no Vue, no API, fully unit-testable. The card,
// the settings line, and the article modal delegate here.

// A 0..1 fraction as a whole percentage (0.8 → "80%"); "" when not a
// finite number.
function formatPercent(x) {
    const n = Number(x);
    if (!Number.isFinite(n)) return "";
    return `${Math.round(n * 100)}%`;
}

// An expected score with up to two decimals, trailing zeros trimmed
// (3.75 → "3.75", 4 → "4"); "" when not a finite number.
function formatScore(x) {
    const n = Number(x);
    if (!Number.isFinite(n)) return "";
    return String(Number(n.toFixed(2)));
}

// The highest-probability entry of a probabilities map ({key, value}), or
// null when the map is absent/unusable. Ties keep the first key in object
// order.
function topProbability(probabilities) {
    if (!probabilities || typeof probabilities !== "object") return null;
    let top = null;
    for (const [key, raw] of Object.entries(probabilities)) {
        const value = Number(raw);
        if (!Number.isFinite(value)) continue;
        if (!top || value > top.value) top = { key, value };
    }
    return top;
}

// The judge chip label next to the points display: "llm" on the chat-LLM
// path, "jev · 60%" on the Jev path (the composite confidence = min answer
// confidence). "" when the item carries no evaluation.
export function judgeChipLabel(item) {
    if (!item || !item.evaluated) return "";
    if (item.judge === "jev") {
        const conf = formatPercent(item.confidence);
        return conf ? `jev · ${conf}` : "jev";
    }
    return item.judge || "llm";
}

// The judge chip tooltip: what each judge path means.
export function judgeChipTitle(item) {
    if (item?.judge === "jev") {
        return "Evaluated by the Jev decision model — the confidence is the minimum answer confidence across the decision questions";
    }
    return "Evaluated by the chat LLM (the llm path carries no calibrated confidence)";
}

// One decisions answer → its display text. Answer shapes (internal/llm
// JevAnswer, stored verbatim in decisions_json):
//   noul:   {type:"noul", noul:0.4} → "p = 40%"
//   score:  {type:"score", score:3.75, probabilities:{"0":0.25,"5":0.75},
//            confidence:0.8}
//           → "expected 3.75 · top level \"5\" (75%) · confidence 80%"
//   choice: {type:"choice", choice:"millions", probabilities:{millions:1},
//            confidence:0.9}
//           → "millions (100%) · confidence 90%"
// Non-object answers render verbatim (the "truncated" size-cap marker);
// unknown types and answers without renderable fields yield "".
function decisionText(answer) {
    if (answer === null || answer === undefined) return "";
    if (typeof answer !== "object") return String(answer);
    const parts = [];
    if (answer.type === "noul") {
        const p = formatPercent(answer.noul);
        if (p) parts.push(`p = ${p}`);
    } else if (answer.type === "score") {
        const score = formatScore(answer.score);
        if (score) parts.push(`expected ${score}`);
        const top = topProbability(answer.probabilities);
        if (top) {
            parts.push(`top level "${top.key}" (${formatPercent(top.value)})`);
        }
    } else if (answer.type === "choice") {
        const choice = String(answer.choice ?? "");
        if (choice) {
            const p = formatPercent(answer.probabilities?.[choice]);
            parts.push(p ? `${choice} (${p})` : choice);
        }
    } else {
        return "";
    }
    const conf = formatPercent(answer.confidence);
    if (conf) parts.push(`confidence ${conf}`);
    return parts.join(" · ");
}

// The get_item decisions object (question id → answer) as display rows in
// object order; unrenderable answers are dropped. [] when absent — llm-judged
// items carry no decisions.
export function decisionRows(decisions) {
    if (!decisions || typeof decisions !== "object") return [];
    const rows = [];
    for (const [id, answer] of Object.entries(decisions)) {
        const text = decisionText(answer);
        if (text) rows.push({ id, text });
    }
    return rows;
}

// The read-only settings line's parts from view.scoring (§15.7): the
// effective + requested judge, the formula source, and the Jev status
// ("model @ base_url" when configured). A resolution problem travels
// separately in `warning`. null when the view carries no scoring block.
export function scoringSummary(scoring) {
    if (!scoring || typeof scoring !== "object") return null;
    const jev = scoring.jev || {};
    let jevText = "";
    if (jev.configured) {
        jevText =
            [jev.model, jev.base_url].filter(Boolean).join(" @ ") ||
            "configured";
    }
    return {
        judge: scoring.judge || "llm",
        requested: scoring.judge_requested || "auto",
        formula: scoring.formula || "default",
        custom: !!scoring.custom,
        jev: jevText,
        warning: jev.warning || "",
    };
}
