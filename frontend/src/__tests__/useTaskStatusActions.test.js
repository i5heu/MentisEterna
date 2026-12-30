import { jest } from "@jest/globals";
import { useTaskEventBus } from "../note-types/shared/useTaskEventBus.js";
import { useTaskStatusActions } from "../note-types/task/useTaskStatusActions.js";
import { useTaskOverviewStatusActions } from "../note-types/taskoverview/useTaskOverviewStatusActions.js";

const subscriptions = [];

function createStatusHarness({
    id = 1,
    editing = false,
    completedAt = "",
    actionResult = {},
} = {}) {
    const state = { status: "todo", completedAt };
    const controls = { editing };
    const execSetStatus = jest.fn().mockResolvedValue(actionResult);
    const emitCustomData = jest.fn();
    const syncCustomData = jest.fn();
    const actions = useTaskStatusActions({
        noteID: () => id,
        editing: () => controls.editing,
        execSetStatus,
        applyStatus: (status, nextCompletedAt) => {
            state.status = status;
            state.completedAt = nextCompletedAt;
        },
        getCompletedAt: () => state.completedAt,
        emitCustomData,
        syncCustomData,
    });
    subscriptions.push(actions.unsubscribe);
    return {
        state,
        controls,
        execSetStatus,
        emitCustomData,
        syncCustomData,
        quickSetStatus: actions.quickSetStatus,
    };
}

function createOverviewHarness({ result, detail }) {
    const execQuickStatus = jest.fn().mockResolvedValue(result);
    const fetchNote = jest.fn().mockResolvedValue(detail);
    const updateLocalTaskStatus = jest.fn();
    const actions = useTaskOverviewStatusActions({
        overviewNoteID: () => 99,
        token: () => "tok",
        execQuickStatus,
        fetchNote,
        updateLocalTaskStatus,
    });
    return {
        execQuickStatus,
        fetchNote,
        updateLocalTaskStatus,
        quickSetStatus: actions.quickSetStatus,
    };
}

afterEach(() => {
    for (const unsubscribe of subscriptions.splice(0)) unsubscribe();
    jest.restoreAllMocks();
});

test("quickSetStatus keeps the server timestamp through the real bus self-echo", async () => {
    const serverTimestamp = "2020-01-02T03:04:05.000Z";
    const origin = createStatusHarness({
        actionResult: { completed_at: serverTimestamp },
    });
    const other = createStatusHarness({ completedAt: "older-server-value" });
    const externalListener = jest.fn();
    subscriptions.push(useTaskEventBus().onStatusChange(externalListener));
    const isoSpy = jest.spyOn(Date.prototype, "toISOString");

    await origin.quickSetStatus("done");

    expect(origin.execSetStatus).toHaveBeenCalledWith(1, "set_status", {
        status: "done",
    });
    expect(origin.state).toEqual({
        status: "done",
        completedAt: serverTimestamp,
    });
    // The origin's own notification must not derive a second timestamp or
    // emit/sync a second time.
    expect(origin.syncCustomData).toHaveBeenCalledTimes(1);
    expect(origin.emitCustomData).not.toHaveBeenCalled();
    expect(other.state).toEqual({
        status: "done",
        completedAt: serverTimestamp,
    });
    expect(other.syncCustomData).toHaveBeenCalledTimes(1);
    expect(externalListener).toHaveBeenCalledWith(
        1,
        "done",
        expect.objectContaining({ completedAt: serverTimestamp }),
    );
    expect(isoSpy).not.toHaveBeenCalled();
});

test("external done notifications never fabricate a client timestamp", () => {
    const knownServerTimestamp = "2021-02-03T04:05:06.000Z";
    const h = createStatusHarness({ completedAt: knownServerTimestamp });
    const isoSpy = jest.spyOn(Date.prototype, "toISOString");

    // Overview/legacy publishers do not have completed_at metadata. Clear the
    // old local value rather than retaining a potentially stale completion or
    // fabricating a new client timestamp.
    useTaskEventBus().emitStatusChange(1, "done");
    expect(h.state).toEqual({ status: "done", completedAt: "" });
    expect(h.syncCustomData).toHaveBeenCalledTimes(1);
    expect(isoSpy).not.toHaveBeenCalled();

    const externalServerTimestamp = "2022-03-04T05:06:07.000Z";
    useTaskEventBus().emitStatusChange(1, "done", {
        completedAt: externalServerTimestamp,
    });
    expect(h.state.completedAt).toBe(externalServerTimestamp);
    expect(isoSpy).not.toHaveBeenCalled();
});

test("an external done with unknown time stays empty in edit mode", () => {
    const h = createStatusHarness({ editing: true, completedAt: "" });

    useTaskEventBus().emitStatusChange(1, "done");

    expect(h.state).toEqual({ status: "done", completedAt: "" });
    expect(h.emitCustomData).toHaveBeenCalledTimes(1);
    expect(h.syncCustomData).not.toHaveBeenCalled();
});

test("overview done refetches the actual response gap and preserves server time on the real bus", async () => {
    const serverTimestamp = "2023-04-05T06:07:08.000Z";
    const openTask = createStatusHarness({ completedAt: "" });
    const overview = createOverviewHarness({
        // The real quick_set_status response has only task_note_id/status.
        result: { task_note_id: 1, status: "done" },
        detail: { plugin: { config: { completed_at: serverTimestamp } } },
    });
    const isoSpy = jest.spyOn(Date.prototype, "toISOString");

    await overview.quickSetStatus(1, "done");

    expect(overview.execQuickStatus).toHaveBeenCalledWith(
        99,
        "quick_set_status",
        { task_note_id: 1, status: "done" },
    );
    expect(overview.fetchNote).toHaveBeenCalledWith("tok", 1);
    expect(overview.updateLocalTaskStatus).toHaveBeenCalledWith(1, "done");
    expect(openTask.state).toEqual({
        status: "done",
        completedAt: serverTimestamp,
    });
    expect(openTask.syncCustomData).toHaveBeenCalledTimes(1);
    expect(isoSpy).not.toHaveBeenCalled();
});

test("overview uses an action-provided completedAt without refetching", async () => {
    const serverTimestamp = "2024-05-06T07:08:09.000Z";
    const openTask = createStatusHarness({ completedAt: "old-value" });
    const overview = createOverviewHarness({
        result: { task_note_id: 1, status: "done", completed_at: serverTimestamp },
        detail: null,
    });

    await overview.quickSetStatus(1, "done");

    expect(overview.fetchNote).not.toHaveBeenCalled();
    expect(openTask.state).toEqual({
        status: "done",
        completedAt: serverTimestamp,
    });
});

test("overview fails closed instead of broadcasting an unknown done timestamp", async () => {
    const openTask = createStatusHarness({
        completedAt: "existing-server-value",
    });
    const externalListener = jest.fn();
    subscriptions.push(useTaskEventBus().onStatusChange(externalListener));
    const overview = createOverviewHarness({
        result: { task_note_id: 1, status: "done" },
        detail: { plugin: { config: { completed_at: "" } } },
    });

    await expect(overview.quickSetStatus(1, "done")).rejects.toThrow(
        "Task completed_at missing after quick_set_status",
    );

    expect(overview.updateLocalTaskStatus).not.toHaveBeenCalled();
    expect(externalListener).not.toHaveBeenCalled();
    expect(openTask.state).toEqual({
        status: "todo",
        completedAt: "existing-server-value",
    });
    expect(openTask.syncCustomData).not.toHaveBeenCalled();
    expect(openTask.emitCustomData).not.toHaveBeenCalled();
});
