<template>
    <div class="overview-dashboard">
        <!-- Stats -->
        <div class="stats-row">
            <div class="stat-card">
                <span class="stat-number">{{ viewData.stats?.total || 0 }}</span>
                <span class="stat-label">Total</span>
            </div>
            <div class="stat-card stat-todo">
                <span class="stat-number">{{ viewData.stats?.todo || 0 }}</span>
                <span class="stat-label">To Do</span>
            </div>
            <div class="stat-card stat-progress">
                <span class="stat-number">{{ viewData.stats?.in_progress || 0 }}</span>
                <span class="stat-label">In Progress</span>
            </div>
            <div class="stat-card stat-done">
                <span class="stat-number">{{ viewData.stats?.done || 0 }}</span>
                <span class="stat-label">Done</span>
            </div>
            <div
                v-if="viewData.stats?.overdue > 0"
                class="stat-card stat-overdue"
            >
                <span class="stat-number">{{ viewData.stats?.overdue }}</span>
                <span class="stat-label">Overdue</span>
            </div>
        </div>

        <!-- Averages -->
        <div class="averages">
            <span v-if="viewData.stats?.avg_priority">
                Avg Priority: {{ viewData.stats.avg_priority.toFixed(1) }}
            </span>
            <span v-if="viewData.stats?.avg_difficulty">
                Avg Difficulty: {{ viewData.stats.avg_difficulty.toFixed(1) }}
            </span>
            <span v-if="viewData.stats?.avg_fun">
                Avg Fun: {{ viewData.stats.avg_fun.toFixed(1) }}
            </span>
            <span v-if="viewData.stats?.total_time_used">
                Total Time: {{ viewData.stats.total_time_used }}
            </span>
        </div>

        <div v-if="editing" class="section config-section-card">
            <h4>⚙ Daily Task Scoring</h4>
            <div class="config-grid">
                <label class="config-field">
                    <span>Base Daily Task Count</span>
                    <input
                        v-model.number="localDailyTaskCount"
                        type="number"
                        min="1"
                        max="50"
                        class="config-input"
                    />
                </label>
                <label class="config-field">
                    <span>Force Include Due Within Days</span>
                    <input
                        v-model.number="localUrgentDueDays"
                        type="number"
                        min="0"
                        max="30"
                        class="config-input"
                    />
                </label>
                <label class="config-field">
                    <span>Due Urgency Weight</span>
                    <input
                        v-model.number="localDueUrgencyWeight"
                        type="number"
                        step="0.25"
                        class="config-input"
                    />
                </label>
                <label class="config-field">
                    <span>Priority Weight</span>
                    <input
                        v-model.number="localPriorityWeight"
                        type="number"
                        step="0.25"
                        class="config-input"
                    />
                </label>
                <label class="config-field">
                    <span>Difficulty Weight</span>
                    <input
                        v-model.number="localDifficultyWeight"
                        type="number"
                        step="0.25"
                        class="config-input"
                    />
                </label>
                <label class="config-field">
                    <span>Fun Weight</span>
                    <input
                        v-model.number="localFunWeight"
                        type="number"
                        step="0.25"
                        class="config-input"
                    />
                </label>
                <label class="config-field">
                    <span>Time Estimation Weight</span>
                    <input
                        v-model.number="localTimeEstimationWeight"
                        type="number"
                        step="0.25"
                        class="config-input"
                    />
                </label>
                <label class="config-field">
                    <span>Fun × Time Weight</span>
                    <input
                        v-model.number="localFunTimeWeight"
                        type="number"
                        step="0.25"
                        class="config-input"
                    />
                </label>
            </div>
            <p class="config-hint">
                Tasks due within {{ localUrgentDueDays }}
                {{ localUrgentDueDays === 1 ? "day" : "days" }} are always
                included. In-progress tasks are also always included unless the
                task disables that behavior. If forced tasks exceed
                {{ localDailyTaskCount }}, daily generation grows automatically.
                Save your changes, then refresh Daily Tasks to persist a new
                generated list.
            </p>
        </div>

        <div v-if="editing" class="section">
            <h4>📈 Open Task Scores ({{ liveScoredOpenTasks.length }})</h4>
            <div v-if="liveScoredOpenTasks.length === 0" class="empty-hint">
                No open tasks to score.
            </div>
            <div v-else class="score-preview-list">
                <div
                    v-for="(task, index) in liveScoredOpenTasks"
                    :key="task.note_id"
                    class="score-preview-card"
                    @click="$emit('selectNote', task.note_id)"
                >
                    <div class="score-preview-header">
                        <span class="score-rank">#{{ index + 1 }}</span>
                        <span class="score-preview-title">{{
                            task.title || "Untitled"
                        }}</span>
                        <span class="score-pill">
                            {{ formatScore(task.generation_score) }}
                        </span>
                    </div>
                    <div class="score-preview-meta">
                        <span :class="'status-dot status-' + task.status"></span>
                        <span>P{{ task.priority }}</span>
                        <span>D{{ task.difficulty }}</span>
                        <span>F{{ task.fun > 0 ? "+" : "" }}{{ task.fun }}</span>
                        <span v-if="task.time_estimation"
                            >⏱ {{ task.time_estimation }}</span
                        >
                        <span v-if="task.due_date">📅 {{ task.due_date }}</span>
                        <span
                            v-for="reason in task.generation_forced_reasons || []"
                            :key="reason"
                            class="force-badge"
                            :class="'force-' + reason"
                        >
                            {{ forceReasonLabel(reason, localUrgentDueDays) }}
                        </span>
                    </div>
                    <div class="score-breakdown">
                        Due {{ signedNumber(task.generation_score_breakdown?.due_urgency) }} ·
                        Priority
                        {{ signedNumber(task.generation_score_breakdown?.priority) }}
                        · Difficulty
                        {{
                            signedNumber(
                                task.generation_score_breakdown?.difficulty,
                            )
                        }}
                        · Fun
                        {{ signedNumber(task.generation_score_breakdown?.fun) }} ·
                        Time
                        {{
                            signedNumber(
                                task.generation_score_breakdown?.time_estimation,
                            )
                        }}
                        · Fun×Time
                        {{
                            signedNumber(task.generation_score_breakdown?.fun_time)
                        }}
                    </div>
                </div>
            </div>
        </div>

        <!-- Daily Tasks -->
        <div class="section">
            <div class="section-header-row">
                <h4>🎯 Daily Tasks</h4>
                <button
                    class="btn-ghost btn-sm"
                    @click="generateDailyTasks"
                    :disabled="loadingDaily"
                >
                    {{ loadingDaily ? "Loading..." : "🔄 Refresh" }}
                </button>
            </div>
            <p class="config-hint daily-hint">
                Base target: {{ localDailyTaskCount }} · currently selected:
                {{ dailyTasks.length }}
            </p>
            <div v-if="dailyTasks.length === 0" class="empty-hint">
                No tasks available. Create some tasks first!
            </div>
            <div v-else class="daily-tasks-grid">
                <div
                    v-for="t in dailyTasks"
                    :key="t.note_id"
                    class="daily-task-card"
                    @click="$emit('selectNote', t.note_id)"
                >
                    <div class="daily-task-title">
                        {{ t.title || "Untitled" }}
                    </div>
                    <div class="daily-task-meta">
                        <span :class="'status-dot status-' + t.status"></span>
                        <span>P{{ t.priority }} D{{ t.difficulty }}</span>
                        <span>F{{ t.fun > 0 ? "+" : "" }}{{ t.fun }}</span>
                        <span v-if="t.due_date">📅 {{ t.due_date }}</span>
                        <span v-if="t.generation_score || t.generation_score === 0">
                            ★ {{ formatScore(t.generation_score) }}
                        </span>
                    </div>
                    <div
                        v-if="t.subtasks_total > 0"
                        class="subtask-progress"
                    >
                        <div class="subtask-progress-bar">
                            <div
                                class="subtask-progress-fill"
                                :style="{ width: subtaskPercent(t) }"
                            ></div>
                        </div>
                        <span class="subtask-progress-label"
                            >{{ t.subtasks_done || 0 }} /
                            {{ t.subtasks_total }}</span
                        >
                    </div>
                    <div
                        v-if="
                            t.generation_forced_reasons &&
                            t.generation_forced_reasons.length > 0
                        "
                        class="daily-task-flags"
                    >
                        <span
                            v-for="reason in t.generation_forced_reasons"
                            :key="reason"
                            class="force-badge"
                            :class="'force-' + reason"
                        >
                            {{ forceReasonLabel(reason, localUrgentDueDays) }}
                        </span>
                    </div>
                    <div v-if="t.status !== 'done'" class="daily-quick-actions">
                        <button
                            class="btn-ghost btn-sm overview-action-btn"
                            :disabled="statusLoading[t.note_id]"
                            @click.stop="quickSetStatus(t.note_id, 'in_progress')"
                            title="Set Doing"
                        >
                            ▶ Doing
                        </button>
                        <button
                            class="btn-ghost btn-sm overview-action-btn"
                            :disabled="statusLoading[t.note_id]"
                            @click.stop="quickSetStatus(t.note_id, 'done')"
                            title="Set Done"
                        >
                            ✓ Done
                        </button>
                    </div>
                </div>
            </div>
        </div>

        <!-- All Tasks with Filters (collapsible) -->
        <div class="section">
            <h4 class="collapsible-header" @click="tasksOpen = !tasksOpen">
                <span class="collapse-arrow">{{ tasksOpen ? "▼" : "▶" }}</span>
                📋 All Tasks ({{ filteredTasks.length }})
            </h4>
            <div v-if="tasksOpen">
                <div class="filters">
                    <select v-model="filterStatus" class="filter-select">
                        <option value="">All Statuses</option>
                        <option value="todo">To Do</option>
                        <option value="in_progress">In Progress</option>
                        <option value="done">Done</option>
                    </select>
                    <input
                        v-model="filterText"
                        type="text"
                        placeholder="Filter by title..."
                        class="filter-text"
                    />
                    <label class="sort-label">
                        Sort:
                        <select v-model="sortBy" class="filter-select filter-sort">
                            <option value="generation_score">Daily Score</option>
                            <option value="priority">Priority</option>
                            <option value="due_date">Due Date</option>
                            <option value="difficulty">Difficulty</option>
                            <option value="fun">Fun</option>
                            <option value="title">Title</option>
                        </select>
                    </label>
                </div>
                <div v-if="filteredTasks.length === 0" class="empty-hint">
                    No tasks match your filters.
                </div>
                <div v-else class="task-list">
                    <div
                        v-for="t in filteredTasks"
                        :key="t.note_id"
                        class="task-row"
                        @click="$emit('selectNote', t.note_id)"
                    >
                        <span :class="'status-dot status-' + t.status"></span>
                        <span class="task-row-title">{{ t.title || "Untitled" }}</span>
                        <span class="task-row-meta">
                            <span v-if="scoreById[t.note_id]"
                                >★ {{ formatScore(scoreById[t.note_id].generation_score) }}</span
                            >
                            <span>P{{ t.priority }}</span>
                            <span>D{{ t.difficulty }}</span>
                            <span
                                :class="
                                    t.fun > 0
                                        ? 'fun-positive'
                                        : t.fun < 0
                                          ? 'fun-negative'
                                          : 'fun-neutral'
                                "
                            >
                                F{{ t.fun > 0 ? "+" : "" }}{{ t.fun }}
                            </span>
                            <span v-if="t.due_date" class="task-row-due"
                                >📅 {{ t.due_date }}</span
                            >
                            <span v-if="t.time_estimation"
                                >⏱ {{ t.time_estimation }}</span
                            >
                        </span>
                        <span
                            v-if="t.recurring !== 'none'"
                            class="recurring-badge"
                            >🔄 {{ t.recurring }}</span
                        >
                        <span
                            v-if="
                                scoreById[t.note_id]?.generation_forced_reasons?.length
                            "
                            class="task-row-flags"
                        >
                            <span
                                v-for="reason in scoreById[t.note_id]
                                    .generation_forced_reasons"
                                :key="reason"
                                class="force-badge"
                                :class="'force-' + reason"
                            >
                                {{ forceReasonLabel(reason, localUrgentDueDays) }}
                            </span>
                        </span>
                        <span
                            v-if="t.status !== 'done'"
                            class="overview-quick-actions"
                        >
                            <button
                                class="btn-ghost btn-sm overview-action-btn"
                                :disabled="statusLoading[t.note_id]"
                                @click.stop="quickSetStatus(t.note_id, 'in_progress')"
                                title="Set Doing"
                            >
                                ▶
                            </button>
                            <button
                                class="btn-ghost btn-sm overview-action-btn"
                                :disabled="statusLoading[t.note_id]"
                                @click.stop="quickSetStatus(t.note_id, 'done')"
                                title="Set Done"
                            >
                                ✓
                            </button>
                        </span>
                    </div>
                </div>
            </div>
        </div>

        <!-- Daily History -->
        <div class="section" v-if="dailyHistory.length > 0">
            <h4 class="collapsible-header" @click="historyOpen = !historyOpen">
                <span class="collapse-arrow">{{ historyOpen ? "▼" : "▶" }}</span>
                📜 Daily History ({{ dailyHistory.length }})
            </h4>
            <div v-if="historyOpen" class="history-list">
                <div
                    v-for="entry in dailyHistory"
                    :key="entry.generated_at"
                    class="history-day"
                >
                    <div class="history-date">
                        {{ formatHistoryDate(entry.generated_at) }}
                    </div>
                    <div class="history-tasks">
                        <span
                            v-for="t in entry.tasks"
                            :key="t.note_id"
                            class="history-task"
                            :class="'status-' + t.status"
                            @click="$emit('selectNote', t.note_id)"
                            :title="t.title"
                        >
                            {{ t.status === "done" ? "✅" : "🔲" }}
                            {{ t.title || "Untitled" }}
                        </span>
                    </div>
                </div>
            </div>
        </div>
    </div>
</template>

<script setup>
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { usePluginAction } from "../shared/usePluginAction.js";
import { useTaskEventBus } from "../shared/useTaskEventBus.js";
import { useTaskOverviewStatusActions } from "./useTaskOverviewStatusActions.js";
import { fetchNote } from "../../api.js";
import {
    forceReasonLabel,
    formatHistoryDate,
    formatScore,
    normalizeTaskOverviewConfig,
    scoreOpenTasks,
    signedNumber,
    subtaskPercent,
} from "./taskScoring.js";

const props = defineProps({
    note: { type: Object, default: null },
    token: { type: String, required: true },
    editing: { type: Boolean, default: false },
    customData: { type: Object, default: null },
    uiSchema: { type: Object, default: null },
});

const emit = defineEmits(["selectNote", "update:customData"]);

const { loading: loadingDaily, execute: execDailyTasks } = usePluginAction(
    () => props.token,
);
const { execute: execQuickStatus } = usePluginAction(() => props.token);
const statusLoading = ref({});

const { onStatusChange, onSubtaskChange } = useTaskEventBus();

const viewData = ref({
    tasks: [],
    scored_open_tasks: [],
    daily_tasks: [],
    daily_history: [],
    stats: {},
});

const localDailyTaskCount = ref(3);
const localUrgentDueDays = ref(3);
const localPriorityWeight = ref(4);
const localDueUrgencyWeight = ref(6);
const localDifficultyWeight = ref(-1);
const localFunWeight = ref(0.75);
const localTimeEstimationWeight = ref(-0.5);
const localFunTimeWeight = ref(0.1);

let hydrating = false;

function hydrateFromProp() {
    hydrating = true;
    const cd = props.customData;
    if (cd && typeof cd === "object") {
        viewData.value = {
            tasks: Array.isArray(cd.tasks) ? cd.tasks : [],
            scored_open_tasks: Array.isArray(cd.scored_open_tasks)
                ? cd.scored_open_tasks
                : [],
            daily_tasks: Array.isArray(cd.daily_tasks) ? cd.daily_tasks : [],
            daily_history: Array.isArray(cd.daily_history)
                ? cd.daily_history
                : [],
            stats: cd.stats || {},
        };
        localDailyTaskCount.value = cd.daily_task_count ?? 3;
        localUrgentDueDays.value = cd.urgent_due_days ?? 3;
        localPriorityWeight.value = cd.priority_weight ?? 4;
        localDueUrgencyWeight.value = cd.due_urgency_weight ?? 6;
        localDifficultyWeight.value = cd.difficulty_weight ?? -1;
        localFunWeight.value = cd.fun_weight ?? 0.75;
        localTimeEstimationWeight.value = cd.time_estimation_weight ?? -0.5;
        localFunTimeWeight.value = cd.fun_time_weight ?? 0.1;
    }
    hydrating = false;
}

function normalizedLocalConfig() {
    return normalizeTaskOverviewConfig({
        daily_task_count: localDailyTaskCount.value,
        urgent_due_days: localUrgentDueDays.value,
        priority_weight: localPriorityWeight.value,
        due_urgency_weight: localDueUrgencyWeight.value,
        difficulty_weight: localDifficultyWeight.value,
        fun_weight: localFunWeight.value,
        time_estimation_weight: localTimeEstimationWeight.value,
        fun_time_weight: localFunTimeWeight.value,
    });
}

function emitConfig() {
    if (hydrating) return;
    emit("update:customData", normalizedLocalConfig());
}

watch(() => props.note?.id, hydrateFromProp, { immediate: true });
watch(
    () => props.customData,
    (cd) => {
        if (hydrating) return;
        if (cd && typeof cd === "object") {
            hydrateFromProp();
        }
    },
);
watch(
    [
        localDailyTaskCount,
        localUrgentDueDays,
        localPriorityWeight,
        localDueUrgencyWeight,
        localDifficultyWeight,
        localFunWeight,
        localTimeEstimationWeight,
        localFunTimeWeight,
    ],
    emitConfig,
);

const effectiveConfig = computed(() => normalizedLocalConfig());

// Filters
const filterStatus = ref("");
const filterText = ref("");
const sortBy = ref("generation_score");

const liveScoredOpenTasks = computed(() =>
    scoreOpenTasks(viewData.value.tasks || [], effectiveConfig.value),
);

const scoreById = computed(() => {
    const map = {};
    for (const task of liveScoredOpenTasks.value) {
        map[task.note_id] = task;
    }
    return map;
});

const filteredTasks = computed(() => {
    let tasks = viewData.value.tasks || [];

    if (filterStatus.value) {
        tasks = tasks.filter((t) => t.status === filterStatus.value);
    }
    if (filterText.value) {
        const q = filterText.value.toLowerCase();
        tasks = tasks.filter((t) => (t.title || "").toLowerCase().includes(q));
    }

    const sorted = [...tasks];
    sorted.sort((a, b) => {
        switch (sortBy.value) {
            case "generation_score":
                return scoreValue(b.note_id) - scoreValue(a.note_id);
            case "priority":
                return (b.priority || 0) - (a.priority || 0);
            case "due_date": {
                const da = a.due_date || "9999-12-31";
                const db = b.due_date || "9999-12-31";
                return da.localeCompare(db);
            }
            case "difficulty":
                return (b.difficulty || 0) - (a.difficulty || 0);
            case "fun":
                return (b.fun || 0) - (a.fun || 0);
            case "title":
                return (a.title || "").localeCompare(b.title || "");
            default:
                return 0;
        }
    });
    return sorted;
});

const dailyTasks = computed(() =>
    (viewData.value.daily_tasks || []).map((task) => {
        const liveScore = scoreById.value[task.note_id];
        return liveScore ? { ...task, ...liveScore } : task;
    }),
);

const tasksOpen = ref(false);
const dailyHistory = computed(() => viewData.value.daily_history || []);
const historyOpen = ref(false);

function scoreValue(noteId) {
    return scoreById.value[noteId]?.generation_score ?? -1000000;
}

async function generateDailyTasks() {
    try {
        const result = await execDailyTasks(props.note.id, "daily_tasks", {});
        if (result && result.daily_tasks) {
            viewData.value = {
                ...viewData.value,
                daily_tasks: result.daily_tasks,
                scored_open_tasks: Array.isArray(result.scored_open_tasks)
                    ? result.scored_open_tasks
                    : viewData.value.scored_open_tasks,
            };
        }
    } catch {
        // keep current daily tasks
    }
}

const { quickSetStatus: runQuickStatus } = useTaskOverviewStatusActions({
    overviewNoteID: () => props.note?.id,
    token: () => props.token,
    execQuickStatus,
    fetchNote,
    updateLocalTaskStatus,
});

async function quickSetStatus(taskNoteId, status) {
    statusLoading.value = { ...statusLoading.value, [taskNoteId]: true };
    try {
        await runQuickStatus(taskNoteId, status);
    } catch {
        // Error handled silently
    } finally {
        statusLoading.value = { ...statusLoading.value, [taskNoteId]: false };
    }
}

function updateLocalTaskStatus(taskNoteId, status) {
    const tasks = (viewData.value.tasks || []).map((task) =>
        task.note_id === taskNoteId ? { ...task, status } : task,
    );
    const daily = (viewData.value.daily_tasks || []).map((task) =>
        task.note_id === taskNoteId ? { ...task, status } : task,
    );
    viewData.value = {
        ...viewData.value,
        tasks,
        daily_tasks: daily,
    };
}

// Keep progress bars in sync when a subtask is toggled from the main view or
// the thread sidebar (the toggle action persists server-side; this patch
// mirrors the new counts locally without a reload).
function updateLocalSubtaskCounts(taskNoteId, done, total) {
    const patch = (tasks) =>
        (tasks || []).map((task) =>
            task.note_id === taskNoteId
                ? { ...task, subtasks_done: done, subtasks_total: total }
                : task,
        );
    viewData.value = {
        ...viewData.value,
        tasks: patch(viewData.value.tasks),
        scored_open_tasks: patch(viewData.value.scored_open_tasks),
        daily_tasks: patch(viewData.value.daily_tasks),
    };
}

const unsubOverview = onStatusChange((noteId, status) => {
    updateLocalTaskStatus(noteId, status);
});
const unsubSubtask = onSubtaskChange((noteId, done, total) => {
    updateLocalSubtaskCounts(noteId, done, total);
});

onBeforeUnmount(() => {
    unsubOverview();
    unsubSubtask();
});
</script>

<style scoped src="./TaskOverviewNoteType.css"></style>

<style>
@import "../task/status-colors.css";
</style>
