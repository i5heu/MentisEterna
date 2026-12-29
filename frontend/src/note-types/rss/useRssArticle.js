import { computed, ref, watch } from "vue";

// Article-modal state and item actions. The parent owns the reader view,
// shared action feedback, and API wrappers; this factory owns only the
// article-specific workflow shared by timeline cards and the modal.
export function useRssArticle({
    token,
    noteId,
    view,
    actionError,
    actionInfo,
    runAction,
    refreshView,
    pluginActionV2,
    onSelectNote,
}) {
    const activeItemId = ref(0);
    const article = ref(null);
    const articleLoading = ref(false);
    const articleError = ref("");
    const summarizing = ref(false);
    let openSeq = 0;

    const activeItem = computed(() => {
        const id = activeItemId.value;
        if (!id || !view.value) return null;
        return (
            (view.value.items || []).find((it) => it.id === id) ||
            (view.value.rejected || []).find((it) => it.id === id) ||
            null
        );
    });

    function closeArticle() {
        activeItemId.value = 0;
        article.value = null;
        articleError.value = "";
    }

    // If the item leaves the view lists (e.g. purged by retention after a
    // refresh), close the modal — its footer actions would otherwise dangle.
    watch(activeItem, (it) => {
        if (!it && activeItemId.value) closeArticle();
    });

    async function openArticle(item) {
        const seq = ++openSeq;
        activeItemId.value = item.id;
        article.value = null;
        articleError.value = "";
        articleLoading.value = true;
        try {
            const res = await pluginActionV2(
                token.value,
                noteId(),
                "get_item",
                { item_id: item.id },
            );
            if (seq === openSeq) article.value = res;
        } catch (e) {
            if (seq === openSeq) articleError.value = e?.message || String(e);
        } finally {
            if (seq === openSeq) articleLoading.value = false;
        }
    }

    async function summarizeArticle(item) {
        summarizing.value = true;
        actionError.value = "";
        try {
            const res = await pluginActionV2(
                token.value,
                noteId(),
                "summarize_item",
                { item_id: item.id },
            );
            if (
                article.value &&
                String(article.value.item_id) === String(item.id)
            ) {
                article.value = {
                    ...article.value,
                    structured_summary: res.structured_summary ?? null,
                    summary_status: "done",
                    summary_error: "",
                };
            }
            await refreshView();
        } catch (e) {
            actionError.value = e?.message || String(e);
        } finally {
            summarizing.value = false;
        }
    }

    async function set_item_state(item, state) {
        const res = await runAction("set_item_state", {
            item_id: item.id,
            state,
        });
        if (!res) return;
        item.state = state;
        await refreshView();
    }

    async function reclassify(item) {
        actionInfo.value = "Re-evaluating…";
        const res = await runAction("reclassify", { item_id: item.id });
        if (!res) return;
        actionInfo.value = `Evaluated: ${Number(res.points ?? 0).toFixed(1)}/10 points (significance ${Number(res.significance ?? 0).toFixed(2)})`;
        await refreshView();
    }

    async function saveAsNote(item) {
        const res = await runAction("save_as_note", { item_id: item.id });
        if (!res) return;
        actionInfo.value = "Saved as note";
        await refreshView();
        if (res.note_id) {
            onSelectNote(res.note_id);
        }
    }

    return {
        activeItemId,
        article,
        articleLoading,
        articleError,
        activeItem,
        summarizing,
        openArticle,
        closeArticle,
        summarizeArticle,
        set_item_state,
        reclassify,
        saveAsNote,
    };
}
