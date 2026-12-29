import { ref } from "vue";
import { useOptionsAdmin } from "../composables/useOptionsAdmin.js";

function createHarness() {
    const api = {
        beginPasskeyRegistration: jest.fn().mockResolvedValue(undefined),
        fetchPrinterStatus: jest.fn().mockResolvedValue({ connected: true }),
        fetchAIStatus: jest.fn().mockResolvedValue({ vss: { available: true } }),
        fetchServerStats: jest.fn().mockResolvedValue({ total_notes: 4 }),
        triggerBackup: jest.fn().mockResolvedValue({ run_id: 7 }),
        reindexNotes: jest.fn().mockResolvedValue({ message: "notes queued" }),
        reindexOCR: jest.fn().mockResolvedValue({ message: "ocr queued" }),
        reindexAllOCR: jest.fn().mockResolvedValue({ message: "all ocr queued" }),
        reindexSTT: jest.fn().mockResolvedValue({ message: "stt queued" }),
        reindexAllSTT: jest.fn().mockResolvedValue({ message: "all stt queued" }),
        refreshAllAutoTags: jest.fn().mockResolvedValue({ message: "", run_id: 9 }),
        recalculateRecipeCategories: jest.fn().mockResolvedValue({ message: "categories queued" }),
        deleteUnknownS3Files: jest.fn().mockResolvedValue({ deleted: 3 }),
        deleteSearchLeftovers: jest.fn().mockResolvedValue({ notes: 2, chunks: 0 }),
    };
    const confirmAction = jest.fn(() => true);
    const admin = useOptionsAdmin({
        token: ref("secret"),
        api,
        confirmAction,
    });
    return { ...api, admin, confirmAction };
}

beforeEach(() => {
    jest.useFakeTimers();
});

afterEach(() => {
    jest.clearAllTimers();
    jest.useRealTimers();
});

describe("useOptionsAdmin status actions", () => {
    it("loads printer, AI, and server payloads with the current token", async () => {
        const h = createHarness();
        await h.admin.checkPrinter();
        await h.admin.checkAI();
        await h.admin.fetchStats();

        expect(h.fetchPrinterStatus).toHaveBeenCalledWith("secret");
        expect(h.fetchAIStatus).toHaveBeenCalledWith("secret");
        expect(h.fetchServerStats).toHaveBeenCalledWith("secret");
        expect(h.admin.printerStatus.value).toEqual({ connected: true });
        expect(h.admin.aiStatus.value).toEqual({ vss: { available: true } });
        expect(h.admin.serverStats.value).toEqual({ total_notes: 4 });
    });

    it("stores the S3 cleanup result", async () => {
        const h = createHarness();
        await h.admin.deleteUnknownS3();

        expect(h.deleteUnknownS3Files).toHaveBeenCalledWith("secret");
        expect(h.admin.deleteUnknownS3Result.value).toEqual({ deleted: 3 });
    });
});

describe("useOptionsAdmin maintenance actions", () => {
    it("reports the backup run id", async () => {
        const h = createHarness();
        await h.admin.triggerBackup();

        expect(h.triggerBackup).toHaveBeenCalledWith("secret");
        expect(h.admin.backupAction.ok).toBe(
            "Backup queued (run #7). Check the job queue for progress.",
        );
    });

    it("honors confirmation before reindexing all OCR or STT files", async () => {
        const h = createHarness();
        h.confirmAction.mockReturnValueOnce(false);
        await h.admin.reindexAllOCR();
        expect(h.reindexAllOCR).not.toHaveBeenCalled();

        await h.admin.reindexAllOCR();
        await h.admin.reindexAllSTT();

        expect(h.confirmAction.mock.calls[0][0]).toContain("ALL OCR");
        expect(h.reindexAllOCR).toHaveBeenCalledWith("secret");
        expect(h.reindexAllSTT).toHaveBeenCalledWith("secret");
        expect(h.admin.reindexAllOCRAction.ok).toBe("all ocr queued");
        expect(h.admin.reindexAllSTTAction.ok).toBe("all stt queued");
    });

    it("maps the remaining reindex and auto-tag actions", async () => {
        const h = createHarness();
        await h.admin.reindexNotes();
        await h.admin.reindexOCR();
        await h.admin.reindexSTT();
        await h.admin.recalculateRecipeCategories();
        await h.admin.refreshAllAutoTags();

        expect(h.reindexNotes).toHaveBeenCalledWith("secret");
        expect(h.reindexOCR).toHaveBeenCalledWith("secret");
        expect(h.reindexSTT).toHaveBeenCalledWith("secret");
        expect(h.recalculateRecipeCategories).toHaveBeenCalledWith("secret");
        expect(h.refreshAllAutoTags).toHaveBeenCalledWith("secret");
        expect(h.admin.reindexNotesAction.ok).toBe("notes queued");
        expect(h.admin.reindexOCRAction.ok).toBe("ocr queued");
        expect(h.admin.reindexSTTAction.ok).toBe("stt queued");
        expect(h.admin.recipeCategoriesAction.ok).toBe("categories queued");
        expect(h.admin.autoTagsAction.ok).toBe(
            "Auto-tag refresh queued (run #9). Check the job queue for progress.",
        );
    });

    it("formats leftover cleanup counts and the clean-database case", async () => {
        const h = createHarness();
        await h.admin.deleteSearchLeftovers();
        expect(h.admin.searchLeftoversAction.ok).toBe("Removed: notes: 2");

        h.deleteSearchLeftovers.mockResolvedValueOnce({ notes: 0, chunks: 0 });
        await h.admin.deleteSearchLeftovers();
        expect(h.admin.searchLeftoversAction.ok).toBe(
            "No orphans found — everything is clean.",
        );
    });
});

describe("useOptionsAdmin passkey registration", () => {
    it("sets the success flag only after registration succeeds", async () => {
        const h = createHarness();
        await h.admin.registerPasskey();

        expect(h.beginPasskeyRegistration).toHaveBeenCalledWith("secret");
        expect(h.admin.regPasskeyOk.value).toBe(true);
    });

    it("maps browser cancellation and clears the success flag", async () => {
        const h = createHarness();
        const error = new Error("NotAllowed");
        error.name = "NotAllowedError";
        h.beginPasskeyRegistration.mockRejectedValueOnce(error);

        await h.admin.registerPasskey();

        expect(h.admin.passkeyAction.err).toBe("Cancelled.");
        expect(h.admin.regPasskeyOk.value).toBe(false);
    });
});
