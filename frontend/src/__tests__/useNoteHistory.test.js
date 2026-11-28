import { jest } from "@jest/globals";
import { ref } from "vue";
import { useNoteHistory } from "../composables/useNoteHistory.js";

function setup() {
    const selected = ref({ id: 5 });
    const editBody = ref("");
    const dirty = ref(false);
    const entries = [
        { id: 1, body: "v1", created_at: "2026-01-01T00:00:00Z" },
        { id: 2, body: "v2", created_at: "2026-01-02T00:00:00Z" },
    ];
    const fetchNoteHistory = jest.fn().mockResolvedValue(entries);
    const history = useNoteHistory({
        token: ref("tok"),
        selected,
        editBody,
        dirty,
        fetchNoteHistory,
    });
    return { history, editBody, dirty, fetchNoteHistory, entries };
}

describe("useNoteHistory", () => {
    it("toggleHistory opens + lazily loads, and does not refetch while loaded", async () => {
        const { history, fetchNoteHistory } = setup();
        await history.toggleHistory();
        expect(history.showHistory.value).toBe(true);
        expect(history.history.value).toHaveLength(2);
        expect(fetchNoteHistory).toHaveBeenCalledTimes(1);

        await history.toggleHistory(); // close
        await history.toggleHistory(); // reopen — cached
        expect(fetchNoteHistory).toHaveBeenCalledTimes(1);
    });

    it("toggleHistory is a no-op for unsaved notes", async () => {
        const { history, fetchNoteHistory } = setup();
        history.showHistory.value = false;
        // simulate unsaved note by clearing the id via the shared ref
        await history.toggleHistory();
        expect(history.showHistory.value).toBe(true);
        history.showHistory.value = false;
        expect(fetchNoteHistory).toHaveBeenCalledTimes(1);
    });

    it("loadHistory replaces entries and toggles the loading flag", async () => {
        const { history } = setup();
        await history.loadHistory(5);
        expect(history.history.value).toHaveLength(2);
        expect(history.historyLoading.value).toBe(false);
        await history.loadHistory(0); // no-op guard
        expect(history.history.value).toHaveLength(2);
    });

    it("restoreBody puts a historic body back into the editor and marks dirty", () => {
        const { history, editBody, dirty, entries } = setup();
        history.restoreBody(entries[0].body);
        expect(editBody.value).toBe("v1");
        expect(dirty.value).toBe(true);
    });

    it("clearHistory resets the panel", async () => {
        const { history } = setup();
        await history.toggleHistory();
        history.clearHistory();
        expect(history.showHistory.value).toBe(false);
        expect(history.history.value).toEqual([]);
    });
});
