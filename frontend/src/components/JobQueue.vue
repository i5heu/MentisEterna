<template>
    <div class="job-queue" :class="{ 'job-queue-inline': inline }">
        <button
            v-if="!inline"
            class="job-queue-toggle"
            :title="'Job queue (' + pendingCount + ' pending)'"
            @click="expanded = !expanded"
        >
            <span class="job-icon">⚙</span>
            <span v-if="pendingCount > 0" class="job-badge">{{
                pendingCount
            }}</span>
        </button>

        <div v-if="inline || expanded" class="job-queue-panel">
            <div v-if="!inline" class="job-panel-header">
                <span>Job Queue</span>
                <button class="btn-ghost" @click="expanded = false">✕</button>
            </div>
            <div v-if="loading && runs.length === 0" class="job-empty">
                Loading…
            </div>
            <div v-else-if="runs.length === 0" class="job-empty">
                No recent jobs.
            </div>
            <div v-else class="job-list">
                <div
                    v-for="run in runs"
                    :key="run.id"
                    class="job-item"
                    :class="'job-' + run.status"
                >
                    <span
                        class="job-status-icon"
                        :class="'icon-' + run.status"
                        >{{ statusIcon(run.status) }}</span
                    >
                    <div class="job-info">
                        <div class="job-title-row">
                            <span class="job-name"
                                >{{ run.plugin_id ? run.plugin_id + "/" : ""
                                }}{{ run.job_name }}</span
                            >
                            <span
                                class="job-priority"
                                v-if="run.priority > 0"
                                title="High-priority (interactive) job"
                                >⚡</span
                            >
                            <span
                                class="job-attempt-count"
                                title="Attempt number (retries + 1)"
                                >#{{ run.retry_count + 1 }}</span
                            >
                            <span
                                v-if="run.retry_count > 0"
                                class="job-retry-count"
                                title="Retries so far"
                                >↻{{ run.retry_count }}</span
                            >
                        </div>
                        <span class="job-time"
                            >{{ fmtTime(run.created_at)
                            }}<template v-if="runDuration(run)">
                                · {{ runDuration(run) }}</template
                            ></span>

                        <!-- Live progress bar for running jobs -->
                        <div
                            v-if="run.status === 'running' && run.progress_total"
                            class="job-progress"
                        >
                            <div class="job-progress-bar">
                                <div
                                    class="job-progress-fill"
                                    :style="{
                                        width:
                                            progressPercent(run) + '%',
                                    }"
                                />
                            </div>
                            <span class="job-progress-label">
                                {{ run.progress_done }}/{{ run.progress_total }}
                            </span>
                        </div>
                        <div
                            v-if="run.status === 'running' && !run.progress_total"
                            class="job-progress-note"
                        >
                            running…
                        </div>
                        <span
                            v-if="run.progress_message && run.status === 'running'"
                            class="job-progress-message"
                            >{{ run.progress_message }}</span
                        >

                        <!-- Delayed retry countdown -->
                        <span
                            v-if="
                                run.status === 'planned' && run.next_run_at
                            "
                            class="job-note"
                            >retry due {{ fmtTime(run.next_run_at) }}</span
                        >
                        <span
                            v-if="
                                run.status === 'failed' ||
                                run.status === 'errored'
                            "
                            class="job-error"
                            >{{ run.error }}</span
                        >
                        <span
                            v-if="
                                run.status === 'completed' ||
                                run.status === 'done'
                            "
                            class="job-result"
                            >{{ run.result }}</span
                        >
                    </div>
                    <div class="job-actions">
                        <button
                            v-if="canCancel(run)"
                            class="btn-ghost job-cancel-btn"
                            title="Cancel"
                            @click="doCancel(run.id)"
                        >
                            ⊘
                        </button>
                        <button
                            v-if="
                                run.status === 'failed' ||
                                run.status === 'errored' ||
                                run.status === 'cancelled'
                            "
                            class="btn-ghost job-retry-btn"
                            title="Retry"
                            @click="doRetry(run.id)"
                        >
                            ↻
                        </button>
                    </div>
                </div>
            </div>
        </div>
    </div>
</template>

<script setup>
import { ref, onMounted, onUnmounted } from "vue";
import { fetchJobs, retryJob, cancelJob } from "../api.js";
import {
    onJobChanged,
    onJobProgress,
    onLiveReady,
} from "../liveEvents.js";
import {
    statusIcon,
    progressPercent,
    canCancel,
    runDuration,
    fmtTime,
    mergeProgress,
    pendingCountFrom,
    collectNewTitleDone,
} from "../jobSystem.js";

const props = defineProps({ token: String, inline: Boolean });
const emit = defineEmits(["job-done"]);

const expanded = ref(false);
const loading = ref(false);
const runs = ref([]);
const pendingCount = ref(0);
const seenDone = ref(new Set());

let loadTimer = null;

async function load() {
    loading.value = true;
    try {
        const data = await fetchJobs(props.token);
        runs.value = data.runs || [];
        pendingCount.value = pendingCountFrom(data);
        for (const evt of collectNewTitleDone(runs.value, seenDone.value)) {
            emit("job-done", evt);
        }
    } catch {
        // Silently ignore errors when polling.
    } finally {
        loading.value = false;
    }
}

async function doRetry(runId) {
    try {
        await retryJob(props.token, runId);
        await load();
    } catch (e) {
        console.error("retry job failed", e);
    }
}

async function doCancel(runId) {
    try {
        await cancelJob(props.token, runId);
        await load();
    } catch (e) {
        console.error("cancel job failed", e);
    }
}

function scheduleLoad() {
    if (loadTimer) return;
    loadTimer = window.setTimeout(() => {
        loadTimer = null;
        load();
    }, 100);
}

// Event-driven refresh: progress events fold into the running row without
// a refetch (buttery smooth), lifecycle events and connection (re)establish
// trigger the debounced reload. No polling — the bus guarantees delivery.
const liveOffs = [];

onMounted(() => {
    load();
    liveOffs.push(
        onJobProgress((msg) => {
            mergeProgress(runs.value, msg.job);
        }),
    );
    liveOffs.push(onJobChanged(scheduleLoad));
    liveOffs.push(onLiveReady(scheduleLoad));
});

onUnmounted(() => {
    while (liveOffs.length) {
        liveOffs.pop()();
    }
    if (loadTimer) {
        window.clearTimeout(loadTimer);
        loadTimer = null;
    }
});
</script>

<style scoped>
.job-queue {
    position: relative;
}

.job-queue-toggle {
    display: flex;
    align-items: center;
    gap: 4px;
    padding: 6px 10px;
    border: 1px solid var(--border-color);
    border-radius: 3px;
    background: var(--panel-bg);
    color: var(--font-color);
    cursor: pointer;
    font-size: 14px;
    transition: background 0.15s;
}

.job-queue-toggle:hover {
    background: var(--raised-bg);
}

.job-icon {
    font-size: 16px;
}

.job-badge {
    background: var(--tag-bg-color);
    color: var(--html-bg);
    border-radius: 3px;
    padding: 0 6px;
    font-size: 11px;
    font-weight: 600;
    line-height: 18px;
    min-width: 18px;
    text-align: center;
}

.job-queue-panel {
    position: absolute;
    bottom: 100%;
    right: 0;
    margin-bottom: 8px;
    width: 340px;
    max-height: 400px;
    overflow-y: auto;
    background: var(--panel-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
    box-shadow: 0 4px 16px var(--shadow-color);
    z-index: 100;
}

/* Inline variant: no absolute positioning, max-height with scroll */
.job-queue-inline .job-queue-panel {
    position: static;
    width: 100%;
    max-height: 300px;
    overflow-y: auto;
    margin-bottom: 0;
    border-radius: 0;
    border: none;
    box-shadow: none;
    background: transparent;
}

.job-panel-header {
    display: flex;
    justify-content: space-between;
    align-items: center;
    padding: 10px 14px;
    border-bottom: 1px solid var(--border-color);
    font-size: 14px;
    font-weight: 600;
    color: var(--font-color);
}

.job-empty {
    padding: 16px 14px;
    color: var(--font-color-secondary);
    font-size: 13px;
}

.job-list {
    padding: 4px 0;
}

.job-item {
    display: flex;
    align-items: center;
    gap: 8px;
    padding: 8px 14px;
    border-bottom: 1px solid var(--border-color);
    font-size: 13px;
    color: var(--font-color);
}

.job-item:last-child {
    border-bottom: none;
}

.job-status-icon {
    flex-shrink: 0;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 22px;
    height: 22px;
    border-radius: 50%;
    font-size: 12px;
    font-family: inherit;
    background: var(--raised-bg);
    color: var(--font-color-secondary);
}

.icon-completed,
.icon-done {
    background: rgba(74, 222, 128, 0.12);
    color: var(--accent-teal);
}

.icon-failed,
.icon-errored {
    background: rgba(248, 113, 113, 0.12);
    color: var(--heading-color);
}

.icon-running {
    background: rgba(59, 130, 246, 0.12);
    color: #60a5fa;
}

.icon-pending,
.icon-planned {
    color: var(--tag-bg-color);
}

.job-info {
    flex: 1;
    min-width: 0;
}

.job-title-row {
    display: flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
}

.job-priority {
    flex-shrink: 0;
    font-size: 11px;
    line-height: 1;
    color: var(--accent-teal);
}

.job-attempt-count {
    flex-shrink: 0;
    font-size: 11px;
    line-height: 1;
    padding: 2px 6px;
    border-radius: 3px;
    background: var(--tag-bg-color);
    color: var(--html-bg);
}

.job-retry-count {
    flex-shrink: 0;
    font-size: 11px;
    line-height: 1;
    padding: 2px 6px;
    border-radius: 3px;
    background: var(--raised-bg);
    color: var(--font-color-secondary);
}

.job-name {
    display: block;
    min-width: 0;
    font-weight: 500;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
}

.job-time {
    display: block;
    font-size: 11px;
    color: var(--font-color-secondary);
    margin-top: 2px;
}

.job-progress {
    display: flex;
    align-items: center;
    gap: 6px;
    margin-top: 4px;
}

.job-progress-bar {
    flex: 1;
    height: 4px;
    background: var(--raised-bg);
    border-radius: 2px;
    overflow: hidden;
    border: 1px solid var(--border-color);
}

.job-progress-fill {
    height: 100%;
    background: var(--accent-teal);
    transition: width 0.3s ease;
}

.job-progress-label {
    flex-shrink: 0;
    font-size: 10px;
    color: var(--font-color-secondary);
    font-variant-numeric: tabular-nums;
}

.job-progress-note {
    display: block;
    font-size: 10px;
    color: var(--font-color-secondary);
    margin-top: 3px;
}

.job-progress-message,
.job-note {
    display: block;
    font-size: 11px;
    color: var(--font-color-secondary);
    margin-top: 2px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
}

.job-error {
    display: block;
    font-size: 11px;
    color: var(--heading-color);
    margin-top: 2px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
}

.job-result {
    display: block;
    font-size: 11px;
    color: var(--font-color-secondary);
    margin-top: 2px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
}

.job-actions {
    flex-shrink: 0;
    display: flex;
    gap: 4px;
}

.job-retry-btn,
.job-cancel-btn {
    padding: 2px 8px;
    font-size: 14px;
    line-height: 1;
}

.job-cancel-btn {
    color: var(--heading-color);
}

/* A spinning text glyph (⟳) wobbles: its ink sits off-axis in the em box
   in most fonts (some render it like a "Q"), so rotating around the
   element center makes it visibly "eiert". A border ring spinner is
   perfectly centered by construction and font-independent. */
.job-running .job-status-icon {
    font-size: 0;
    color: transparent;
    border: 1.5px solid rgba(96, 165, 250, 0.25);
    border-top-color: #60a5fa;
    animation: spin 0.9s linear infinite;
}

@keyframes spin {
    from {
        transform: rotate(0deg);
    }
    to {
        transform: rotate(360deg);
    }
}
</style>
