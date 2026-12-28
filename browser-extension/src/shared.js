(function (root, factory) {
    const api = factory();
    if (typeof module === "object" && module.exports) {
        module.exports = api;
    } else if (!root.MentisClipper) {
        root.MentisClipper = api;
    }
})(globalThis, function () {
    "use strict";

    const MAX_URL_LENGTH = 2048;
    const MAX_TITLE_LENGTH = 300;
    const MAX_CONTENT_LENGTH = 100000;
    const TRUNCATED_NOTICE = "\n\n_[Clipped content truncated]_";

    // Go's unicode.IsSpace set, used by strings.TrimSpace and strings.Fields.
    // JavaScript's \s and trim() differ at U+0085 and U+FEFF, so do not use
    // them where the server contract requires an exact normalization match.
    const GO_SPACE_SOURCE = "\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000";
    const GO_SPACE = new RegExp(`[${GO_SPACE_SOURCE}]`, "u");
    const GO_SPACES = new RegExp(`[${GO_SPACE_SOURCE}]+`, "gu");
    const GO_TRIM = new RegExp(`^[${GO_SPACE_SOURCE}]+|[${GO_SPACE_SOURCE}]+$`, "gu");

    function goTrim(value) {
        return String(value ?? "").replace(GO_TRIM, "");
    }

    function goFields(value) {
        const trimmed = goTrim(value);
        return trimmed ? trimmed.split(GO_SPACES) : [];
    }

    function runes(value) {
        return Array.from(String(value ?? ""));
    }

    function normalizeContent(raw) {
        const content = goTrim(String(raw ?? "").replace(/\r\n?/g, "\n"));
        if (!content) return "";
        const points = runes(content);
        if (points.length <= MAX_CONTENT_LENGTH) return content;
        return points.slice(0, MAX_CONTENT_LENGTH).join("") + TRUNCATED_NOTICE;
    }

    function normalizeTitle(raw) {
        const title = goFields(raw).join(" ");
        if (!title) return "Web clip";
        const points = runes(title);
        if (points.length <= MAX_TITLE_LENGTH) return title;
        return points.slice(0, MAX_TITLE_LENGTH - 1).join("") + "…";
    }

    function normalizeSourceUrl(raw) {
        const value = goTrim(raw);
        if (!value) throw new Error("Page URL is required.");
        if (runes(value).length > MAX_URL_LENGTH) {
            throw new Error(`Page URL exceeds ${MAX_URL_LENGTH} characters.`);
        }
        if (/[\u0000-\u0020\u007f<>]/.test(value) || GO_SPACE.test(value)) {
            throw new Error("Page URL contains whitespace, control characters, or angle brackets.");
        }
        let parsed;
        try {
            parsed = new URL(value);
        } catch (_error) {
            throw new Error("Page URL must be an absolute http(s) URL.");
        }
        if ((parsed.protocol !== "http:" && parsed.protocol !== "https:") || !parsed.hostname) {
            throw new Error("Page URL must be an absolute http(s) URL.");
        }
        if (parsed.username || parsed.password) {
            throw new Error("Page URL must not contain credentials.");
        }
        // Go validates escapes in path/fragment but preserves RawQuery verbatim.
        // Match that boundary instead of rejecting bare '%' in query strings.
        if (/%(?![0-9A-Fa-f]{2})/.test(parsed.pathname) ||
            /%(?![0-9A-Fa-f]{2})/.test(parsed.hash)) {
            throw new Error("Page URL contains an invalid percent escape.");
        }
        return parsed.toString();
    }

    function normalizeServerUrl(raw) {
        const value = goTrim(raw);
        if (!value) throw new Error("Server URL is required.");
        let parsed;
        try {
            parsed = new URL(value);
        } catch (_error) {
            throw new Error("Server URL must be an absolute http(s) URL.");
        }
        if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
            throw new Error("Server URL must use http or https.");
        }
        if (parsed.username || parsed.password) {
            throw new Error("Server URL must not contain credentials.");
        }
        if (parsed.pathname !== "/" || parsed.search || parsed.hash) {
            throw new Error("Server URL must be the app origin without a path, query, or fragment.");
        }
        return parsed.origin;
    }

    function parseParentId(raw) {
        if (raw === null || raw === undefined || raw === "") return null;
        if (typeof raw !== "string" && typeof raw !== "number") {
            throw new Error("Parent note ID must be a positive integer.");
        }
        const value = Number(raw);
        if (!Number.isSafeInteger(value) || value <= 0) {
            throw new Error("Parent note ID must be a positive integer.");
        }
        return value;
    }

    function parseTags(raw) {
        const values = Array.isArray(raw) ? raw : [raw];
        const seen = new Set();
        const tags = [];
        for (const value of values) {
            for (const part of String(value ?? "").split(",")) {
                let tag = goTrim(part);
                while (tag.startsWith("#")) tag = goTrim(tag.slice(1));
                tag = goFields(tag).join(" ").toLowerCase();
                if (!tag || seen.has(tag)) continue;
                seen.add(tag);
                tags.push(tag);
            }
        }
        return tags;
    }

    function parseSettings(raw) {
        const value = raw && typeof raw === "object" ? raw : {};
        const ingestToken = goTrim(value.ingestToken);
        if (!ingestToken) {
            throw new Error("Ingest token is required. Set INGEST_TOKEN on the server and copy it here.");
        }
        return {
            serverUrl: normalizeServerUrl(value.serverUrl),
            ingestToken,
            parentId: parseParentId(value.parentId),
            tags: parseTags(value.tags),
            openNote: value.openNote !== false,
        };
    }

    function buildWebClipPayload(clip, settings) {
        const value = clip && typeof clip === "object" ? clip : {};
        const content = normalizeContent(value.content);
        if (!content) throw new Error("The page or selection has no text to save.");
        return {
            title: normalizeTitle(value.title),
            url: normalizeSourceUrl(value.url),
            content,
            parent_id: settings && settings.parentId !== null && settings.parentId !== undefined
                ? parseParentId(settings.parentId)
                : null,
            tags: parseTags(settings && settings.tags),
        };
    }

    return {
        MAX_URL_LENGTH,
        MAX_TITLE_LENGTH,
        MAX_CONTENT_LENGTH,
        TRUNCATED_NOTICE,
        normalizeContent,
        normalizeTitle,
        normalizeSourceUrl,
        normalizeServerUrl,
        parseParentId,
        parseTags,
        parseSettings,
        buildWebClipPayload,
    };
});
