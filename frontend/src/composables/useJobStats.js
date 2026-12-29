import { ref } from "vue";

// Event-driven job statistics for the options view. Lifecycle hooks stay in
// the caller; API, event-bus, and timer functions are injected for testing.
export function useJobStats({
    token,
    fetchJobStats,
    onJobChanged,
    onLiveReady,
    setTimeoutFn,
    clearTimeoutFn,
}) {
    const jobStats = ref(null);
    let jobStatsTimer = null;
    const liveOffs = [];

    async function loadJobStats() {
        try {
            jobStats.value = await fetchJobStats(token.value);
        } catch {
            // Job stats are best-effort; the queue still shows below.
        }
    }

    function scheduleJobStats() {
        if (jobStatsTimer) return;
        jobStatsTimer = setTimeoutFn(() => {
            jobStatsTimer = null;
            loadJobStats();
        }, 500);
    }

    function start() {
        loadJobStats();
        liveOffs.push(onJobChanged(scheduleJobStats));
        liveOffs.push(onLiveReady(scheduleJobStats));
    }

    function stop() {
        while (liveOffs.length) {
            liveOffs.pop()();
        }
        if (jobStatsTimer) {
            clearTimeoutFn(jobStatsTimer);
            jobStatsTimer = null;
        }
    }

    return { jobStats, loadJobStats, scheduleJobStats, start, stop };
}
