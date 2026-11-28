import { ref } from "vue";

// Normalize a user-typed tag: strip leading #'s, collapse inner whitespace,
// lowercase.
export function normalizeTagName(name) {
    return name
        .trim()
        .replace(/^#+/, "")
        .trim()
        .replace(/\s+/g, " ")
        .toLowerCase();
}

// Tag editing (manual tags) + auto-tag refresh for the selected note.
export function useNoteTags({
    token,
    selected,
    dirty,
    saving,
    editTags,
    fetchTags,
    generateAutoTags,
}) {
    const tagSearch = ref("");
    const tagOptions = ref([]);
    const autoTagsRefreshing = ref(false);
    const autoTagsError = ref("");
    const autoTagsInfo = ref("");

    // Hydrate from a fetched note detail (selectNote / save / live refresh).
    function hydrateTags(detail) {
        editTags.value = Array.isArray(detail?.tags) ? [...detail.tags] : [];
        autoTagsRefreshing.value = false;
        autoTagsError.value = "";
        autoTagsInfo.value = "";
    }

    // Reset for a brand-new (unsaved) note.
    function resetTags() {
        editTags.value = [];
        tagSearch.value = "";
        tagOptions.value = [];
    }

    async function onTagInput() {
        const q = normalizeTagName(tagSearch.value);
        try {
            const result = await fetchTags(token.value, q || "");
            tagOptions.value = Array.isArray(result) ? result : [];
        } catch {
            tagOptions.value = [];
        }
    }

    function addTag(name) {
        name = normalizeTagName(name);
        if (!name) return;
        if (!editTags.value.includes(name)) {
            editTags.value.push(name);
            dirty.value = true;
        }
        tagSearch.value = "";
        tagOptions.value = [];
    }

    function addTagFromSearch() {
        const trimmed = tagSearch.value.trim();
        if (trimmed) {
            addTag(trimmed);
        }
    }

    function onTagBackspace() {
        if (tagSearch.value === "" && editTags.value.length > 0) {
            editTags.value.pop();
            dirty.value = true;
        }
    }

    async function refreshAutoTags() {
        if (
            !selected.value?.id ||
            autoTagsRefreshing.value ||
            dirty.value ||
            saving.value
        ) {
            return;
        }
        autoTagsRefreshing.value = true;
        autoTagsError.value = "";
        autoTagsInfo.value = "";
        try {
            const result = await generateAutoTags(token.value, selected.value.id);
            selected.value = {
                ...selected.value,
                auto_tags: Array.isArray(result?.auto_tags)
                    ? result.auto_tags
                    : [],
            };
            autoTagsInfo.value = "Auto tags refreshed.";
        } catch (e) {
            autoTagsError.value = e.message;
        } finally {
            autoTagsRefreshing.value = false;
        }
    }

    return {
        editTags,
        tagSearch,
        tagOptions,
        autoTagsRefreshing,
        autoTagsError,
        autoTagsInfo,
        hydrateTags,
        resetTags,
        onTagInput,
        addTag,
        addTagFromSearch,
        onTagBackspace,
        refreshAutoTags,
    };
}
