import { ref } from "vue";
import { useAdminAction } from "./useAdminAction.js";

// Admin and maintenance actions for OptionsView. The token, API module, and
// confirmation prompt are injected so every action remains unit-testable.
export function useOptionsAdmin({ token, api, confirmAction }) {
    // Printer / AI status: busy/err via useAdminAction, payload kept locally.
    const printerAction = useAdminAction({ fallbackError: "Failed to check printer status" });
    const printerStatus = ref(null);
    const aiAction = useAdminAction({ fallbackError: "Failed to check AI status" });
    const aiStatus = ref(null);

    // Passkey
    const passkeyAction = useAdminAction({ fallbackError: "Registration failed" });
    const regPasskeyOk = ref(false);

    // Backup
    const backupAction = useAdminAction({ fallbackError: "Backup failed" });

    // Reindex
    const reindexNotesAction = useAdminAction({ fallbackError: "Re-index failed" });
    const reindexOCRAction = useAdminAction({ fallbackError: "Re-index OCR failed" });
    const reindexAllOCRAction = useAdminAction({ fallbackError: "Re-index all OCR failed" });
    const reindexSTTAction = useAdminAction({ fallbackError: "Re-index STT failed" });
    const reindexAllSTTAction = useAdminAction({ fallbackError: "Re-index all STT failed" });
    const autoTagsAction = useAdminAction({ fallbackError: "Auto-tag refresh failed" });
    const recipeCategoriesAction = useAdminAction({ fallbackError: "Ingredient category recalculation failed" });

    // Delete search leftovers
    const searchLeftoversAction = useAdminAction({ fallbackError: "Search leftover cleanup failed" });

    // Delete unknown S3 files
    const unknownS3Action = useAdminAction({ fallbackError: "S3 cleanup failed" });
    const deleteUnknownS3Result = ref(null);

    // Server stats
    const serverStatsAction = useAdminAction({ fallbackError: "Failed to load server stats" });
    const serverStats = ref(null);

    async function registerPasskey() {
        regPasskeyOk.value = false;
        const done = await passkeyAction.run(
            () => api.beginPasskeyRegistration(token.value).then(() => true),
            {
                mapError: (e) =>
                    e.name === "NotAllowedError" || e.message?.includes("NotAllowed")
                        ? "Cancelled."
                        : e.message || "Registration failed",
            },
        );
        regPasskeyOk.value = done === true;
    }

    async function checkPrinter() {
        printerStatus.value = await printerAction.run(() => api.fetchPrinterStatus(token.value));
    }

    async function checkAI() {
        aiStatus.value = await aiAction.run(() => api.fetchAIStatus(token.value));
    }

    async function triggerBackup() {
        await backupAction.run(
            async () => {
                const res = await api.triggerBackup(token.value);
                return `Backup queued (run #${res.run_id}). Check the job queue for progress.`;
            },
            { okTtlMs: 10000 },
        );
    }

    async function reindexNotes() {
        await reindexNotesAction.run(
            async () => (await api.reindexNotes(token.value)).message,
            { okTtlMs: 10000 },
        );
    }

    async function reindexOCR() {
        await reindexOCRAction.run(
            async () => (await api.reindexOCR(token.value)).message,
            { okTtlMs: 10000 },
        );
    }

    async function reindexSTT() {
        await reindexSTTAction.run(
            async () => (await api.reindexSTT(token.value)).message,
            { okTtlMs: 10000 },
        );
    }

    async function reindexAllOCR() {
        if (!confirmAction("⚠️ This will re-index ALL OCR files, even those already indexed. This may take a long time and consume API resources. Continue?")) {
            return;
        }
        await reindexAllOCRAction.run(
            async () => (await api.reindexAllOCR(token.value)).message,
            { okTtlMs: 10000 },
        );
    }

    async function reindexAllSTT() {
        if (!confirmAction("⚠️ This will re-index ALL STT files, even those already indexed. This may take a long time and consume API resources. Continue?")) {
            return;
        }
        await reindexAllSTTAction.run(
            async () => (await api.reindexAllSTT(token.value)).message,
            { okTtlMs: 10000 },
        );
    }

    async function refreshAllAutoTags() {
        await autoTagsAction.run(
            async () => {
                const res = await api.refreshAllAutoTags(token.value);
                return (
                    res.message ||
                    `Auto-tag refresh queued (run #${res.run_id}). Check the job queue for progress.`
                );
            },
            { okTtlMs: 10000 },
        );
    }

    async function recalculateRecipeCategories() {
        await recipeCategoriesAction.run(
            async () => (await api.recalculateRecipeCategories(token.value)).message,
            { okTtlMs: 10000 },
        );
    }

    async function deleteUnknownS3() {
        deleteUnknownS3Result.value = await unknownS3Action.run(() => api.deleteUnknownS3Files(token.value));
    }

    async function deleteSearchLeftovers() {
        await searchLeftoversAction.run(async () => {
            const res = await api.deleteSearchLeftovers(token.value);
            const parts = [];
            for (const [key, count] of Object.entries(res)) {
                if (count > 0) parts.push(`${key}: ${count}`);
            }
            return parts.length > 0
                ? "Removed: " + parts.join(", ")
                : "No orphans found — everything is clean.";
        });
    }

    async function fetchStats() {
        serverStats.value = await serverStatsAction.run(() => api.fetchServerStats(token.value));
    }

    return {
        printerAction,
        printerStatus,
        checkPrinter,
        aiAction,
        aiStatus,
        checkAI,
        passkeyAction,
        regPasskeyOk,
        registerPasskey,
        backupAction,
        triggerBackup,
        reindexNotesAction,
        reindexNotes,
        reindexOCRAction,
        reindexOCR,
        reindexAllOCRAction,
        reindexAllOCR,
        reindexSTTAction,
        reindexSTT,
        reindexAllSTTAction,
        reindexAllSTT,
        autoTagsAction,
        refreshAllAutoTags,
        recipeCategoriesAction,
        recalculateRecipeCategories,
        searchLeftoversAction,
        deleteSearchLeftovers,
        unknownS3Action,
        deleteUnknownS3Result,
        deleteUnknownS3,
        serverStatsAction,
        serverStats,
        fetchStats,
    };
}
