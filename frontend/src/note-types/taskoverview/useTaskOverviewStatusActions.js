import { useTaskEventBus } from "../shared/useTaskEventBus.js";

function actionCompletedAt(result) {
    return result?.completed_at || result?.completedAt || "";
}

function detailCompletedAt(detail) {
    return (
        detail?.plugin?.config?.completed_at ||
        detail?.plugin?.config?.completedAt ||
        detail?.custom_data?.completed_at ||
        detail?.custom_data?.completedAt ||
        ""
    );
}

/**
 * Overview quick-status actions persist on the server but historically returned
 * no completion timestamp. Refetch only when the response cannot supply it so
 * legacy bus listeners never have to guess or clear a valid server value.
 */
export function useTaskOverviewStatusActions({
    overviewNoteID,
    token,
    execQuickStatus,
    fetchNote,
    updateLocalTaskStatus,
}) {
    const { emitStatusChange } = useTaskEventBus();

    async function quickSetStatus(taskNoteId, status) {
        const result = await execQuickStatus(overviewNoteID(), "quick_set_status", {
            task_note_id: taskNoteId,
            status,
        });
        let completedAt = actionCompletedAt(result);
        if (status === "done" && !completedAt) {
            const detail = await fetchNote(token(), taskNoteId);
            completedAt = detailCompletedAt(detail);
            if (!completedAt) {
                // Fail closed: an unknown timestamp must never reach Task's
                // legacy listener and clear the server-owned completion value.
                throw new Error("Task completed_at missing after quick_set_status");
            }
        }
        updateLocalTaskStatus(taskNoteId, status);
        emitStatusChange(taskNoteId, status, { completedAt });
    }

    return { quickSetStatus };
}
