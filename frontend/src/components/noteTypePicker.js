// Pure helpers for the searchable note-type picker (NoteTypePicker.vue).
// Deliberately free of Vue so the filtering, ranking, and keyboard math is
// unit-testable in node (src/__tests__/noteTypePicker.test.js).

// Filter + rank picker options ({ value, label }) against a query.
//
// An empty/blank query returns every option in registry order. Otherwise an
// option matches when the query is a case-insensitive substring of its label
// or its value; matches are ranked exact-label > label-prefix >
// label-substring > value-substring, stable (registry order) within a tier.
export function filterTypeOptions(options, query) {
    const q = (query || "").trim().toLowerCase();
    if (!q) return options.slice();
    const ranked = [];
    options.forEach((opt, index) => {
        const label = (opt.label || "").toLowerCase();
        const value = (opt.value || "").toLowerCase();
        let tier = -1;
        if (label === q) tier = 0;
        else if (label.startsWith(q)) tier = 1;
        else if (label.includes(q)) tier = 2;
        else if (value.includes(q)) tier = 3;
        if (tier >= 0) ranked.push({ opt, index, tier });
    });
    ranked.sort((a, b) => a.tier - b.tier || a.index - b.index);
    return ranked.map((entry) => entry.opt);
}

// Index of the option whose value equals `value`, or -1 when absent.
export function selectedIndex(options, value) {
    return options.findIndex((opt) => opt.value === value);
}

// Move a highlight index by `delta`, clamped to [0, length - 1] (no wrap,
// like a native select). From no highlight (-1), ArrowDown enters at the
// first option and ArrowUp at the last. An empty list yields -1.
export function moveHighlight(index, delta, length) {
    if (length <= 0) return -1;
    let start;
    if (index >= 0 && index < length) {
        start = index;
    } else {
        start = delta >= 0 ? -1 : length;
    }
    return Math.min(Math.max(start + delta, 0), length - 1);
}
