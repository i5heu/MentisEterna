import { nextTick, ref } from "vue";
import { useRssArticle } from "../useRssArticle.js";

function deferred() {
    let resolve;
    let reject;
    const promise = new Promise((res, rej) => {
        resolve = res;
        reject = rej;
    });
    return { promise, resolve, reject };
}

function createHarness() {
    const items = [
        { id: 1, state: "new" },
        { id: 2, state: "read" },
    ];
    const rejected = [{ id: 3, state: "new" }];
    const view = ref({ items, rejected });
    const actionError = ref("");
    const actionInfo = ref("");
    const runAction = jest.fn().mockResolvedValue({ ok: true });
    const refreshView = jest.fn().mockResolvedValue(undefined);
    const pluginActionV2 = jest.fn().mockResolvedValue({ item_id: 1 });
    const onSelectNote = jest.fn();
    const workflow = useRssArticle({
        token: ref("token"),
        noteId: () => 42,
        view,
        actionError,
        actionInfo,
        runAction,
        refreshView,
        pluginActionV2,
        onSelectNote,
    });
    return {
        items,
        rejected,
        view,
        actionError,
        actionInfo,
        runAction,
        refreshView,
        pluginActionV2,
        onSelectNote,
        workflow,
    };
}

describe("useRssArticle article loading", () => {
    test("opens an item with the exact get_item request and loading transitions", async () => {
        const h = createHarness();
        const pending = deferred();
        h.pluginActionV2.mockReturnValueOnce(pending.promise);

        const opening = h.workflow.openArticle(h.items[0]);
        expect(h.workflow.activeItemId.value).toBe(1);
        expect(h.workflow.activeItem.value).toEqual(h.items[0]);
        expect(h.workflow.article.value).toBeNull();
        expect(h.workflow.articleError.value).toBe("");
        expect(h.workflow.articleLoading.value).toBe(true);
        expect(h.pluginActionV2).toHaveBeenCalledWith(
            "token",
            42,
            "get_item",
            { item_id: 1 },
        );

        const detail = { item_id: 1, content: "article body" };
        pending.resolve(detail);
        await opening;
        expect(h.workflow.article.value).toEqual(detail);
        expect(h.workflow.articleLoading.value).toBe(false);
        expect(h.workflow.articleError.value).toBe("");
    });

    test("discards a stale response when two opens resolve out of order", async () => {
        const h = createHarness();
        const first = deferred();
        const second = deferred();
        h.pluginActionV2
            .mockReturnValueOnce(first.promise)
            .mockReturnValueOnce(second.promise);

        const firstOpen = h.workflow.openArticle(h.items[0]);
        const secondOpen = h.workflow.openArticle(h.items[1]);
        second.resolve({ item_id: 2, content: "newest" });
        await secondOpen;
        first.resolve({ item_id: 1, content: "stale" });
        await firstOpen;

        expect(h.workflow.activeItemId.value).toBe(2);
        expect(h.workflow.article.value).toEqual({
            item_id: 2,
            content: "newest",
        });
        expect(h.workflow.articleLoading.value).toBe(false);
        expect(h.workflow.articleError.value).toBe("");
    });

    test("records get_item failures and clears loading", async () => {
        const h = createHarness();
        h.pluginActionV2.mockRejectedValueOnce(new Error("load failed"));

        await h.workflow.openArticle(h.items[0]);
        expect(h.workflow.article.value).toBeNull();
        expect(h.workflow.articleError.value).toBe("load failed");
        expect(h.workflow.articleLoading.value).toBe(false);
    });

    test("close during a load retains the original late-result semantics", async () => {
        const h = createHarness();
        const pending = deferred();
        h.pluginActionV2.mockReturnValueOnce(pending.promise);

        const opening = h.workflow.openArticle(h.items[0]);
        h.workflow.closeArticle();
        expect(h.workflow.activeItemId.value).toBe(0);
        expect(h.workflow.article.value).toBeNull();
        expect(h.workflow.articleError.value).toBe("");
        expect(h.workflow.articleLoading.value).toBe(true);

        pending.resolve({ item_id: 1, content: "late" });
        await opening;
        expect(h.workflow.activeItemId.value).toBe(0);
        expect(h.workflow.article.value).toEqual({
            item_id: 1,
            content: "late",
        });
        expect(h.workflow.articleLoading.value).toBe(false);
    });

    test("finds rejected items and auto-closes when the active item disappears", async () => {
        const h = createHarness();
        h.pluginActionV2.mockResolvedValueOnce({ item_id: 3 });
        await h.workflow.openArticle(h.rejected[0]);
        expect(h.workflow.activeItem.value).toEqual(h.rejected[0]);

        h.view.value = { ...h.view.value, rejected: [] };
        await nextTick();
        expect(h.workflow.activeItemId.value).toBe(0);
        expect(h.workflow.activeItem.value).toBeNull();
        expect(h.workflow.article.value).toBeNull();
    });
});

describe("useRssArticle summarization", () => {
    test("patches only the matching article, forces done, and refreshes", async () => {
        const h = createHarness();
        const pending = deferred();
        h.pluginActionV2.mockReturnValueOnce(pending.promise);
        h.workflow.article.value = {
            item_id: "1",
            content: "body",
            summary_status: "pending",
            summary_error: "old",
        };
        h.actionError.value = "old error";

        const summarizing = h.workflow.summarizeArticle(h.items[0]);
        expect(h.workflow.summarizing.value).toBe(true);
        expect(h.actionError.value).toBe("");
        expect(h.pluginActionV2).toHaveBeenCalledWith(
            "token",
            42,
            "summarize_item",
            { item_id: 1 },
        );
        expect(h.runAction).not.toHaveBeenCalled();

        const summary = { what_changed: ["A fact"] };
        pending.resolve({ structured_summary: summary });
        await summarizing;
        expect(h.workflow.article.value).toEqual({
            item_id: "1",
            content: "body",
            structured_summary: summary,
            summary_status: "done",
            summary_error: "",
        });
        expect(h.refreshView).toHaveBeenCalledTimes(1);
        expect(h.workflow.summarizing.value).toBe(false);
    });

    test("does not patch an article belonging to another item", async () => {
        const h = createHarness();
        const otherArticle = { item_id: 99, summary_status: "pending" };
        h.workflow.article.value = otherArticle;
        h.pluginActionV2.mockResolvedValueOnce({
            structured_summary: { what_changed: ["Ignored"] },
        });

        await h.workflow.summarizeArticle(h.items[0]);
        expect(h.workflow.article.value).toEqual(otherArticle);
        expect(h.refreshView).toHaveBeenCalledTimes(1);
    });

    test("records summarization errors without refreshing", async () => {
        const h = createHarness();
        h.pluginActionV2.mockRejectedValueOnce(new Error("summary failed"));

        await h.workflow.summarizeArticle(h.items[0]);
        expect(h.actionError.value).toBe("summary failed");
        expect(h.refreshView).not.toHaveBeenCalled();
        expect(h.workflow.summarizing.value).toBe(false);
    });
});

describe("useRssArticle shared item actions", () => {
    test("set_item_state mutates the item and refreshes after success", async () => {
        const h = createHarness();
        await h.workflow.set_item_state(h.items[0], "starred");
        expect(h.runAction).toHaveBeenCalledWith("set_item_state", {
            item_id: 1,
            state: "starred",
        });
        expect(h.items[0].state).toBe("starred");
        expect(h.refreshView).toHaveBeenCalledTimes(1);
    });

    test("set_item_state leaves the item untouched on a null result", async () => {
        const h = createHarness();
        h.runAction.mockResolvedValueOnce(null);
        await h.workflow.set_item_state(h.items[0], "read");
        expect(h.items[0].state).toBe("new");
        expect(h.refreshView).not.toHaveBeenCalled();
    });

    test("reclassify reports the formatted evaluation and refreshes", async () => {
        const h = createHarness();
        h.runAction.mockResolvedValueOnce({ points: 7.25, significance: 0.806 });
        await h.workflow.reclassify(h.items[0]);
        expect(h.runAction).toHaveBeenCalledWith("reclassify", { item_id: 1 });
        expect(h.actionInfo.value).toBe(
            "Evaluated: 7.3/10 points (significance 0.81)",
        );
        expect(h.refreshView).toHaveBeenCalledTimes(1);
    });

    test("saveAsNote reports, refreshes, and selects the created note", async () => {
        const h = createHarness();
        h.runAction.mockResolvedValueOnce({ note_id: 99 });
        await h.workflow.saveAsNote(h.items[0]);
        expect(h.runAction).toHaveBeenCalledWith("save_as_note", { item_id: 1 });
        expect(h.actionInfo.value).toBe("Saved as note");
        expect(h.refreshView).toHaveBeenCalledTimes(1);
        expect(h.onSelectNote).toHaveBeenCalledWith(99);
        expect(h.refreshView.mock.invocationCallOrder[0]).toBeLessThan(
            h.onSelectNote.mock.invocationCallOrder[0],
        );
    });
});
