import { useTaskEventBus } from "../shared/useTaskEventBus.js";

/**
 * Own the Task quick-status action and its cross-component status subscription.
 * Collaborators are injected so the real module-level event bus can be tested
 * without mounting an SFC.
 */
export function useTaskStatusActions({
    noteID,
    editing,
    execSetStatus,
    applyStatus,
    getCompletedAt,
    emitCustomData,
    syncCustomData,
}) {
    const { emitStatusChange, onStatusChange } = useTaskEventBus();
    // Symbols are local to this component instance and never enter a payload.
    const origin = Symbol("task-status-origin");

    async function quickSetStatus(status) {
        const id = noteID();
        if (!id) return;
        try {
            const result = await execSetStatus(id, "set_status", { status });
            const completedAt =
                status === "done"
                    ? result?.completed_at || getCompletedAt()
                    : "";
            applyStatus(status, completedAt);
            // The action is already persisted. Sync the parent without marking
            // it dirty, then notify other components with server metadata.
            syncCustomData();
            emitStatusChange(id, status, { origin, completedAt });
        } catch {
            // usePluginAction owns the visible action error.
        }
    }

    const unsubscribe = onStatusChange((id, status, metadata) => {
        if (id !== noteID() || metadata?.origin === origin) return;
        // A remote done notification may not carry a timestamp. Clear an old
        // local value until a full note load supplies server truth; never
        // invent a client timestamp or retain a potentially stale completion.
        const completedAt =
            status === "done" ? metadata?.completedAt || "" : "";
        applyStatus(status, completedAt);
        if (editing()) {
            emitCustomData();
        } else {
            syncCustomData();
        }
    });

    return { quickSetStatus, unsubscribe };
}
