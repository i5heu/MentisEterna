<template>
    <div class="task-editor">
        <!-- Status -->
        <div class="task-field">
            <label class="task-label">Status</label>
            <select v-if="editing" v-model="localStatus" class="task-select">
                <option value="todo">To Do</option>
                <option value="in_progress">In Progress</option>
                <option value="done">Done</option>
            </select>
            <span
                v-else
                class="task-value status-badge"
                :class="'status-' + localStatus"
            >
                {{
                    localStatus === "todo"
                        ? "📋 To Do"
                        : localStatus === "in_progress"
                          ? "🔄 In Progress"
                          : "✅ Done"
                }}
            </span>
        </div>

        <!-- Quick status buttons (view mode only) -->
        <div v-if="!editing" class="quick-status-row">
            <button
                class="btn-ghost btn-sm quick-status-btn"
                :class="{ active: localStatus === 'todo' }"
                :disabled="setLoading"
                @click="quickSetStatus('todo')"
            >
                📋 Todo
            </button>
            <button
                class="btn-ghost btn-sm quick-status-btn"
                :class="{ active: localStatus === 'in_progress' }"
                :disabled="setLoading"
                @click="quickSetStatus('in_progress')"
            >
                🔄 Doing
            </button>
            <button
                class="btn-ghost btn-sm quick-status-btn"
                :class="{ active: localStatus === 'done' }"
                :disabled="setLoading"
                @click="quickSetStatus('done')"
            >
                ✅ Done
            </button>
            <span v-if="setError" class="quick-status-error">{{
                setError
            }}</span>
        </div>

        <!-- Daily generation inclusion -->
        <div class="task-field">
            <label class="task-label">Daily Task Generation</label>
            <label v-if="editing" class="task-checkbox-row">
                <input
                    v-model="localPendingDoesNotForceDailyInclusion"
                    type="checkbox"
                />
                <span>Don't auto-include this task while it is In Progress</span>
            </label>
            <span v-else class="task-value">
                {{
                    localPendingDoesNotForceDailyInclusion
                        ? "In-progress does not force daily inclusion"
                        : "In-progress will always be included in daily generation"
                }}
            </span>
        </div>

        <!-- Priority -->
        <div class="task-field">
            <label class="task-label">
                Priority: <strong>{{ localPriority }}</strong>
            </label>
            <input
                v-if="editing"
                type="range"
                v-model.number="localPriority"
                min="0"
                max="10"
                step="1"
                class="task-range"
            />
            <div v-else class="range-bar">
                <div
                    class="range-fill priority-fill"
                    :style="{ width: (localPriority / 10) * 100 + '%' }"
                ></div>
            </div>
        </div>

        <!-- Difficulty -->
        <div class="task-field">
            <label class="task-label">
                Difficulty: <strong>{{ localDifficulty }}</strong>
            </label>
            <input
                v-if="editing"
                type="range"
                v-model.number="localDifficulty"
                min="0"
                max="10"
                step="1"
                class="task-range"
            />
            <div v-else class="range-bar">
                <div
                    class="range-fill difficulty-fill"
                    :style="{ width: (localDifficulty / 10) * 100 + '%' }"
                ></div>
            </div>
        </div>

        <!-- Fun -->
        <div class="task-field">
            <label class="task-label">
                Fun: <strong :class="funClass">{{ localFun }}</strong>
            </label>
            <input
                v-if="editing"
                type="range"
                v-model.number="localFun"
                min="-5"
                max="5"
                step="1"
                class="task-range"
            />
            <div v-else class="range-bar fun-bar">
                <div
                    class="range-fill fun-fill"
                    :class="funClass"
                    :style="funBarStyle"
                ></div>
            </div>
        </div>

        <!-- Description -->
        <div class="task-field">
            <label class="task-label">Description</label>
            <textarea
                v-if="editing"
                v-model="localDescription"
                rows="4"
                class="task-textarea"
                placeholder="Detailed task description..."
            ></textarea>
            <p v-else class="task-value desc-value">
                {{ localDescription || "—" }}
            </p>
        </div>

        <!-- Subtasks -->
        <div class="task-field">
            <label class="task-label">Subtasks</label>
            <ul class="subtask-list">
                <li
                    v-for="(st, idx) in localSubtasks"
                    :key="idx"
                    class="subtask-row"
                >
                    <input
                        type="checkbox"
                        class="subtask-check"
                        :checked="st.checked"
                        :disabled="subtaskToggling[st.id]"
                        @change="handleSubtaskChange(st, $event)"
                    />
                    <div class="subtask-body">
                        <input
                            v-if="editing"
                            v-model="st.label"
                            class="subtask-text"
                            placeholder="Subtask..."
                            @keydown.enter="addSubtask"
                        />
                        <span
                            v-else
                            class="subtask-label"
                            :class="{ done: st.checked }"
                            >{{ st.label || "—" }}</span
                        >
                        <input
                            v-if="editing"
                            v-model="st.description"
                            class="subtask-desc"
                            placeholder="Description (optional)..."
                        />
                        <span
                            v-else-if="st.description"
                            class="subtask-desc-label"
                            :class="{ done: st.checked }"
                            >{{ st.description }}</span
                        >
                    </div>
                    <button
                        v-if="editing"
                        class="btn-ghost btn-sm subtask-remove"
                        @click="removeSubtask(idx)"
                    >
                        ✕
                    </button>
                </li>
            </ul>
            <div class="subtask-actions">
                <button
                    v-if="editing"
                    class="btn-ghost btn-sm"
                    @click="addSubtask"
                >
                    + Add Subtask
                </button>
                <button
                    class="btn-ghost btn-sm"
                    :disabled="generating"
                    @click="generateSubTasks"
                >
                    {{ generating ? "Generating…" : "Generate Subtasks" }}
                </button>
            </div>
            <p v-if="!editing && localSubtasks.length === 0" class="task-value">—</p>
            <p v-if="!editing && toggleError" class="subtask-toggle-error">
                {{ toggleError }}
            </p>
            <p v-if="generateError" class="subtask-toggle-error">{{ generateError }}</p>
        </div>

        <!-- Due Date -->
        <div class="task-field">
            <label class="task-label">Due Date</label>
            <input
                v-if="editing"
                type="date"
                v-model="localDueDate"
                class="task-date"
            />
            <span v-else class="task-value">{{ localDueDate || "—" }}</span>
        </div>

        <!-- Time Estimation -->
        <div class="task-field">
            <label class="task-label">Time Estimation</label>
            <input
                v-if="editing"
                v-model="localTimeEstimation"
                placeholder="e.g. 2h, 30m, 1d"
                class="task-text"
            />
            <span v-else class="task-value">{{
                localTimeEstimation || "—"
            }}</span>
        </div>

        <!-- Time Used -->
        <div class="task-field">
            <label class="task-label">Time Used</label>
            <input
                v-if="editing"
                v-model="localTimeUsed"
                placeholder="e.g. 1h30m"
                class="task-text"
            />
            <span v-else class="task-value">{{ localTimeUsed || "—" }}</span>
        </div>

        <!-- Recurring -->
        <div class="task-field">
            <label class="task-label">Recurring</label>
            <select v-if="editing" v-model="localRecurring" class="task-select">
                <option value="none">None</option>
                <option value="daily">Daily</option>
                <option value="weekly">Weekly</option>
                <option value="monthly">Monthly</option>
                <option value="custom">Custom (days)</option>
            </select>
            <span v-else class="task-value">
                {{ localRecurring === "none" ? "—" : localRecurring }}
                <template v-if="localRecurring === 'custom'">
                    (every {{ localRecurringDays }} day{{
                        localRecurringDays !== 1 ? "s" : ""
                    }})</template
                >
            </span>
        </div>

        <!-- Custom Recurring Days -->
        <div v-if="localRecurring === 'custom'" class="task-field">
            <label class="task-label">Recurring Interval (days)</label>
            <input
                v-if="editing"
                type="number"
                v-model.number="localRecurringDays"
                min="1"
                class="task-text task-number"
            />
            <span v-else class="task-value"
                >Every {{ localRecurringDays }} day{{
                    localRecurringDays !== 1 ? "s" : ""
                }}</span
            >
        </div>

        <!-- Completed At (read-only) -->
        <div v-if="localCompletedAt" class="task-field">
            <label class="task-label">Completed</label>
            <span class="task-value completed-date">{{
                formatDate(localCompletedAt)
            }}</span>
        </div>
    </div>
</template>

<script setup>
import { ref, computed, onBeforeUnmount } from "vue";
import { usePluginAction } from "../shared/usePluginAction.js";
import { useNoteTypeSync } from "../shared/useNoteTypeSync.js";
import { useTaskEventBus } from "../shared/useTaskEventBus.js";
import { useTaskStatusActions } from "./useTaskStatusActions.js";
import { fetchNote } from "../../api.js";
import { liveSeq, subscribeEvents } from "../../liveEvents.js";

const props = defineProps({
    note: { type: Object, default: null },
    token: { type: String, required: true },
    editing: { type: Boolean, default: false },
    customData: { type: Object, default: null },
    uiSchema: { type: Object, default: null },
    disableCustomDataUpdates: { type: Boolean, default: false },
});

const emit = defineEmits(["selectNote", "update:customData", "syncCustomData"]);

const {
    loading: setLoading,
    error: setError,
    execute: execSetStatus,
} = usePluginAction(() => props.token);

const {
    error: toggleError,
    execute: execToggleSubtask,
} = usePluginAction(() => props.token);
const subtaskToggling = ref({});

const { execute: execGenerateSubtasks } = usePluginAction(() => props.token);
const generating = ref(false);
const generateError = ref("");
let pendingRunID = null;
let offJobWatch = null;
let runWatchdogTimer = 0;

const { emitSubtaskChange } = useTaskEventBus();

// Local copies
const localStatus = ref("todo");
const localDifficulty = ref(0);
const localFun = ref(0);
const localPriority = ref(0);
const localDescription = ref("");
const localDueDate = ref("");
const localTimeEstimation = ref("");
const localTimeUsed = ref("");
const localRecurring = ref("none");
const localRecurringDays = ref(0);
const localCompletedAt = ref("");
const localPendingDoesNotForceDailyInclusion = ref(false);
const localSubtasks = ref([]);

function readLocalDraft() {
    return {
        status: localStatus.value,
        difficulty: localDifficulty.value,
        fun: localFun.value,
        priority: localPriority.value,
        description: localDescription.value,
        due_date: localDueDate.value,
        time_estimation: localTimeEstimation.value,
        time_used: localTimeUsed.value,
        recurring: localRecurring.value,
        recurring_days: localRecurringDays.value,
        completed_at: localCompletedAt.value,
        pending_does_not_force_daily_inclusion:
            localPendingDoesNotForceDailyInclusion.value,
        subtasks: localSubtasks.value.map((s) => ({
            id: s.id || 0,
            label: s.label,
            description: s.description,
            checked: s.checked,
        })),
    };
}

function normalizeTaskDraft(raw, { currentDraft = null } = {}) {
    const cd = raw || {};
    const currentSubtasks = Array.isArray(currentDraft?.subtasks)
        ? currentDraft.subtasks
        : [];
    return {
        status: cd.status || "todo",
        difficulty: cd.difficulty ?? 0,
        fun: cd.fun ?? 0,
        priority: cd.priority ?? 0,
        description: cd.description || "",
        due_date: cd.due_date || "",
        time_estimation: cd.time_estimation || "",
        time_used: cd.time_used || "",
        recurring: cd.recurring || "none",
        recurring_days: cd.recurring_days ?? 0,
        completed_at: cd.completed_at || "",
        pending_does_not_force_daily_inclusion:
            cd.pending_does_not_force_daily_inclusion ?? false,
        subtasks: Array.isArray(cd.subtasks)
            ? cd.subtasks.map((s, index) => ({
                  // update:customData intentionally omits server ids. Preserve
                  // them when canonicalizing that echo; genuine server payloads
                  // carry their own ids and still win.
                  id: s.id || currentSubtasks[index]?.id || 0,
                  label: s.label || "",
                  description: s.description || "",
                  checked: !!s.checked,
              }))
            : [],
    };
}

function applyTaskDraft(cd) {
    localStatus.value = cd.status;
    localDifficulty.value = cd.difficulty;
    localFun.value = cd.fun;
    localPriority.value = cd.priority;
    localDescription.value = cd.description;
    localDueDate.value = cd.due_date;
    localTimeEstimation.value = cd.time_estimation;
    localTimeUsed.value = cd.time_used;
    localRecurring.value = cd.recurring;
    localRecurringDays.value = cd.recurring_days;
    localCompletedAt.value = cd.completed_at;
    localPendingDoesNotForceDailyInclusion.value =
        cd.pending_does_not_force_daily_inclusion;
    localSubtasks.value = cd.subtasks;
}

function serializeTaskDraft(cd) {
    // Keep the persisted shape unchanged: subtask ids are local action handles,
    // not part of this config payload.
    return {
        status: cd.status,
        difficulty: cd.difficulty,
        fun: cd.fun,
        priority: cd.priority,
        description: cd.description,
        due_date: cd.due_date,
        time_estimation: cd.time_estimation,
        time_used: cd.time_used,
        recurring: cd.recurring,
        recurring_days: cd.recurring_days,
        completed_at: cd.completed_at,
        pending_does_not_force_daily_inclusion:
            cd.pending_does_not_force_daily_inclusion,
        subtasks: cd.subtasks.map((s) => ({
            label: s.label,
            description: s.description,
            checked: s.checked,
        })),
    };
}

const noteTypeSync = useNoteTypeSync(props, emit, {
    sources: [
        localStatus,
        localDifficulty,
        localFun,
        localPriority,
        localDescription,
        localDueDate,
        localTimeEstimation,
        localTimeUsed,
        localRecurring,
        localRecurringDays,
        localCompletedAt,
        localPendingDoesNotForceDailyInclusion,
        localSubtasks,
    ],
    readDraft: readLocalDraft,
    applyDraft: applyTaskDraft,
    normalize: normalizeTaskDraft,
    serialize: serializeTaskDraft,
    snapshot: (data) => normalizeTaskDraft(data),
    // View-mode mutations are persisted by their actions and use the manual
    // sync path below instead of dirtying the parent's edit draft.
    shouldEmit: () => props.editing,
    syncEventName: "syncCustomData",
});

function emitCustomData() {
    noteTypeSync.emitUpdate({ force: true });
}

// Like emitCustomData, but for changes that are ALREADY persisted server-side
// (view-mode actions). Keeps the parent's draft in sync so edit-mode hydration
// is correct, without marking the note dirty and tripping the unsaved-changes
// warning on navigation.
function syncCustomData() {
    noteTypeSync.emitSync();
}

const { quickSetStatus, unsubscribe: unsubStatus } = useTaskStatusActions({
    noteID: () => props.note?.id,
    editing: () => props.editing,
    execSetStatus,
    applyStatus: (status, completedAt) => {
        localStatus.value = status;
        localCompletedAt.value = completedAt;
    },
    getCompletedAt: () => localCompletedAt.value,
    emitCustomData,
    syncCustomData,
});

function handleSubtaskChange(st, event) {
    st.checked = event.target.checked;
    if (props.editing) return; // edit mode: watcher emits, parent saves
    if (!props.note?.id) return;
    if (!st.id) {
        if (props.disableCustomDataUpdates) {
            // The thread preview has no safe partial metadata save path.
            // Revert the optimistic toggle and make the unsupported action
            // visible instead of emitting into an unhandled channel.
            st.checked = !st.checked;
            toggleError.value =
                "Save new subtasks in the main editor before toggling them in the thread preview.";
            return;
        }
        // No server id yet — fall back to the manual save path.
        emitCustomData();
        return;
    }
    void toggleSubtask(st);
}

async function toggleSubtask(st) {
    subtaskToggling.value = { ...subtaskToggling.value, [st.id]: true };
    try {
        await execToggleSubtask(props.note.id, "toggle_subtask", {
            subtask_id: st.id,
            checked: st.checked,
        });
        // Action already persisted; sync the parent draft without dirtying it.
        syncCustomData();
        // Notify task overviews so their progress bars update without reload.
        emitSubtaskChange(
            props.note.id,
            localSubtasks.value.filter((s) => s.checked).length,
            localSubtasks.value.length,
        );
    } catch {
        // Revert the optimistic flip so the UI matches the server.
        st.checked = !st.checked;
        syncCustomData();
    } finally {
        subtaskToggling.value = { ...subtaskToggling.value, [st.id]: false };
    }
}

function addSubtask() {
    localSubtasks.value.push({ label: "", description: "", checked: false });
}

function removeSubtask(idx) {
    localSubtasks.value.splice(idx, 1);
}

async function generateSubTasks() {
    if (!props.note?.id || generating.value) return;
    generateError.value = "";
    // Capture the event-stream position BEFORE the action: the completion
    // event can land before this POST resolves, and the bus replays exactly
    // the events after this seq to the late subscriber — no poll needed.
    const preSeq = liveSeq();
    try {
        const result = await execGenerateSubtasks(props.note.id, "generate_subtasks", {});
        pendingRunID = result?.job_run_id ?? null;
        generating.value = true;
        watchRun(pendingRunID, preSeq);
    } catch (e) {
        generateError.value = e?.message || "Failed to start subtask generation";
    }
}

function settleRun(job) {
    if (!pendingRunID) return;
    if (job.status === "done") {
        pendingRunID = null;
        void refreshGeneratedSubtasks();
    } else if (job.status === "errored") {
        pendingRunID = null;
        generating.value = false;
        generateError.value = job.error || "Subtask generation failed";
    } else if (job.status === "cancelled") {
        pendingRunID = null;
        generating.value = false;
        generateError.value = "Subtask generation was cancelled";
    }
}

// Event-driven completion watch: subscribe to jobs.changed from the action's
// event-stream position. The bus replays the completion event even when the
// job finished before the action POST resolved (the old race), and the
// reliable replay log covers a reconnecting connection — no HTTP fallback
// poll is needed anymore. A watchdog timer bounds the spinner in case the
// stream stays silent (server gone).
function stopRunWatch() {
    if (runWatchdogTimer) {
        window.clearTimeout(runWatchdogTimer);
        runWatchdogTimer = 0;
    }
    if (offJobWatch) {
        offJobWatch();
        offJobWatch = null;
    }
}

function watchRun(runID, sinceSeq) {
    stopRunWatch();
    if (!runID) return;
    let off = null;
    let stopped = false;
    const teardown = () => {
        if (stopped) return;
        stopped = true;
        if (off) {
            off();
            off = null;
        }
        if (offJobWatch === teardown) offJobWatch = null;
        if (runWatchdogTimer) {
            window.clearTimeout(runWatchdogTimer);
            runWatchdogTimer = 0;
        }
    };
    // Install the teardown before subscribing: replay may invoke the callback
    // synchronously, before subscribeEvents returns its unsubscribe function.
    offJobWatch = teardown;
    off = subscribeEvents(
        ["jobs.changed"],
        (msg) => {
            const job = msg.job;
            if (!job || job.run_id !== runID || stopped) return;
            teardown();
            settleRun(job);
        },
        { sinceSeq },
    );
    if (stopped) {
        // The completion was replayed synchronously. teardown ran before `off`
        // existed, so dispose the late-returned subscription exactly once and
        // do not arm a watchdog for an already-settled run.
        if (off) {
            off();
            off = null;
        }
        return;
    }
    runWatchdogTimer = window.setTimeout(() => {
        runWatchdogTimer = 0;
        if (pendingRunID === runID) {
            teardown();
            pendingRunID = null;
            generating.value = false;
            generateError.value = "Subtask generation timed out";
        }
    }, 90_000);
}

async function refreshGeneratedSubtasks() {
    // One retry on a transient fetchNote failure: a single dropped request
    // used to leave the editor with no rows and no error message (the
    // job itself had succeeded — found by the browser E2E suite).
    for (let attempt = 0; attempt < 2; attempt++) {
        try {
            const detail = await fetchNote(props.token, props.note.id);
            const cfg = detail?.plugin?.config || detail?.custom_data || {};
            const subtasks = Array.isArray(cfg.subtasks) ? cfg.subtasks : [];
            localSubtasks.value = subtasks.map((s) => ({
                id: s.id || 0,
                label: s.label || "",
                description: s.description || "",
                checked: !!s.checked,
            }));
            syncCustomData(); // parent draft in sync; not dirty
            return;
        } catch {
            if (attempt === 0) {
                await new Promise((r) => setTimeout(r, 2000));
            }
        }
    }
    // Both attempts failed: surface it instead of failing silently —
    // the NotesView refresh may still renew the note on its own.
    generating.value = false;
    generateError.value = "Failed to load generated subtasks — reload the note";
}

// Computed styles
const funClass = computed(() => {
    if (localFun.value > 0) return "fun-positive";
    if (localFun.value < 0) return "fun-negative";
    return "fun-neutral";
});

const funBarStyle = computed(() => {
    const val = localFun.value;
    // Fun scale: -5 to 5, map to 0%-100%
    const pct = ((val + 5) / 10) * 100;
    return { width: pct + "%" };
});

function formatDate(dateStr) {
    if (!dateStr) return "—";
    try {
        return new Date(dateStr).toLocaleDateString(undefined, {
            year: "numeric",
            month: "short",
            day: "numeric",
        });
    } catch {
        return dateStr;
    }
}

onBeforeUnmount(unsubStatus);
onBeforeUnmount(stopRunWatch);
</script>

<style scoped>
.task-editor {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
}

.task-field {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
}

.task-label {
    font-size: 0.85rem;
    font-weight: 600;
    color: var(--font-color-secondary);
}

.task-value {
    font-size: 0.9rem;
    color: var(--font-color);
}

.task-textarea {
    width: 100%;
    padding: 0.4rem 0.5rem;
    font-size: 0.9rem;
    border: 1px solid var(--border-color);
    border-radius: 4px;
    resize: vertical;
    font-family: inherit;
}

.task-textarea:focus {
    border-color: var(--accent-teal);
    outline: none;
}

.task-text {
    width: 100%;
    max-width: 16rem;
    padding: 0.3rem 0.5rem;
    font-size: 0.9rem;
    border: 1px solid var(--border-color);
    border-radius: 4px;
}

.task-text:focus {
    border-color: var(--accent-teal);
    outline: none;
}

.task-checkbox-row {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    font-size: 0.9rem;
    color: var(--font-color);
}

.task-number {
    max-width: 6rem;
}

.task-date {
    width: 100%;
    max-width: 12rem;
    padding: 0.3rem 0.5rem;
    font-size: 0.9rem;
    border: 1px solid var(--border-color);
    border-radius: 4px;
}

.task-date:focus {
    border-color: var(--accent-teal);
    outline: none;
}

.task-select {
    width: 100%;
    max-width: 14rem;
    padding: 0.3rem 0.5rem;
    font-size: 0.9rem;
    color: var(--font-color);
    border: 1px solid var(--border-color);
    border-radius: 4px;
    background: var(--raised-bg);
}

.task-select:focus {
    border-color: var(--accent-teal);
    outline: none;
}

/* Quick status buttons */
.quick-status-row {
    display: flex;
    gap: 0.4rem;
    flex-wrap: wrap;
    align-items: center;
    margin-top: 0.3rem;
}

.quick-status-btn {
    padding: 0.25rem 0.6rem;
    font-size: 0.78rem;
    border-radius: 4px;
    transition: all 0.15s;
}

.quick-status-btn.active {
    background: var(--accent-teal);
    color: var(--font-color);
    border-color: var(--accent-teal);
}

.quick-status-btn:hover:not(:disabled):not(.active) {
    background: var(--panel-bg);
    color: var(--font-color);
}

.quick-status-error {
    font-size: 0.75rem;
    color: var(--heading-color);
    margin-left: 0.5rem;
}

.task-range {
    width: 100%;
    max-width: 16rem;
    accent-color: var(--accent-teal);
}

.range-bar {
    width: 100%;
    max-width: 16rem;
    height: 6px;
    background: var(--border-color);
    border-radius: 3px;
    overflow: hidden;
}

.range-fill {
    height: 100%;
    border-radius: 3px;
    transition: width 0.2s ease;
}

.priority-fill {
    background: var(--heading-color);
}

.difficulty-fill {
    background: var(--header-title-color);
}

.fun-bar {
    background: linear-gradient(
        to right,
        var(--heading-color),
        var(--font-color-secondary),
        var(--accent-teal)
    );
}

.fun-fill {
    background: transparent;
}

.status-badge {
    display: inline-block;
    padding: 0.15rem 0.5rem;
    border-radius: 4px;
    font-size: 0.85rem;
    font-weight: 600;
}

.fun-positive {
    color: var(--accent-teal);
}

.fun-negative {
    color: var(--heading-color);
}

.fun-neutral {
    color: var(--font-color-secondary);
}

.desc-value {
    white-space: pre-wrap;
    line-height: 1.5;
}

.completed-date {
    font-size: 0.8rem;
    color: var(--font-color-secondary);
    font-style: italic;
}

.subtask-list {
    list-style: none;
    padding: 0;
    margin: 0;
    display: flex;
    flex-direction: column;
    gap: 0.35rem;
}

.subtask-row {
    display: flex;
    align-items: flex-start;
    gap: 0.5rem;
}

.subtask-check {
    accent-color: var(--accent-teal);
    margin-top: 0.3rem;
}

.subtask-body {
    flex: 1;
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 0.2rem;
}

.subtask-text {
    width: 100%;
    padding: 0.3rem 0.5rem;
    font-size: 0.9rem;
    border: 1px solid var(--border-color);
    border-radius: 4px;
}

.subtask-text:focus,
.subtask-desc:focus {
    border-color: var(--accent-teal);
    outline: none;
}

.subtask-desc {
    width: 100%;
    padding: 0.2rem 0.5rem;
    font-size: 0.8rem;
    color: var(--font-color-secondary);
    border: 1px solid var(--border-color);
    border-radius: 4px;
}

.subtask-label {
    font-size: 0.9rem;
    color: var(--font-color);
}

.subtask-label.done {
    text-decoration: line-through;
    color: var(--font-color-secondary);
}

.subtask-desc-label {
    font-size: 0.8rem;
    color: var(--font-color-secondary);
    line-height: 1.4;
}

.subtask-desc-label.done {
    text-decoration: line-through;
}

.subtask-remove {
    color: var(--font-color-secondary);
    margin-top: 0.15rem;
}

.subtask-toggle-error {
    font-size: 0.75rem;
    color: var(--heading-color);
    margin: 0.25rem 0 0;
}

.subtask-actions {
    display: flex;
    gap: 0.5rem;
    margin-top: 0.35rem;
}
</style>

<style>
@import "./status-colors.css";
</style>
