import { ref } from "vue";
import { useJobStats } from "../composables/useJobStats.js";

function createHarness() {
    const payload = { queue: { planned: 2 } };
    const fetchJobStats = jest.fn().mockResolvedValue(payload);
    const offJob = jest.fn();
    const offLive = jest.fn();
    const onJobChanged = jest.fn(() => offJob);
    const onLiveReady = jest.fn(() => offLive);
    const timers = new Map();
    let nextTimerID = 1;
    const setTimeoutFn = jest.fn((fn, ms) => {
        const id = nextTimerID++;
        timers.set(id, { fn, ms });
        return id;
    });
    const clearTimeoutFn = jest.fn((id) => timers.delete(id));
    const stats = useJobStats({
        token: ref("secret"),
        fetchJobStats,
        onJobChanged,
        onLiveReady,
        setTimeoutFn,
        clearTimeoutFn,
    });
    return {
        stats,
        payload,
        fetchJobStats,
        offJob,
        offLive,
        onJobChanged,
        onLiveReady,
        timers,
        setTimeoutFn,
        clearTimeoutFn,
    };
}

describe("useJobStats", () => {
    it("loads stats and subscribes to job and live-ready events on start", async () => {
        const h = createHarness();
        h.stats.start();
        await Promise.resolve();

        expect(h.fetchJobStats).toHaveBeenCalledWith("secret");
        expect(h.stats.jobStats.value).toEqual(h.payload);
        expect(h.onJobChanged).toHaveBeenCalledWith(h.stats.scheduleJobStats);
        expect(h.onLiveReady).toHaveBeenCalledWith(h.stats.scheduleJobStats);
    });

    it("debounces scheduled reloads and loads when the timer fires", async () => {
        const h = createHarness();
        h.stats.scheduleJobStats();
        h.stats.scheduleJobStats();

        expect(h.setTimeoutFn).toHaveBeenCalledTimes(1);
        expect(h.setTimeoutFn.mock.calls[0][1]).toBe(500);
        const [{ fn }] = h.timers.values();
        fn();
        await Promise.resolve();

        expect(h.fetchJobStats).toHaveBeenCalledTimes(1);
        expect(h.stats.jobStats.value).toEqual(h.payload);
    });

    it("unsubscribes and clears a pending timer on stop", () => {
        const h = createHarness();
        h.stats.start();
        h.stats.scheduleJobStats();
        const timerID = h.setTimeoutFn.mock.results[0].value;

        h.stats.stop();

        expect(h.offJob).toHaveBeenCalledTimes(1);
        expect(h.offLive).toHaveBeenCalledTimes(1);
        expect(h.clearTimeoutFn).toHaveBeenCalledWith(timerID);
        expect(h.timers.size).toBe(0);
    });

    it("keeps the last good stats when a refresh fails", async () => {
        const h = createHarness();
        await h.stats.loadJobStats();
        h.fetchJobStats.mockRejectedValueOnce(new Error("unavailable"));

        await h.stats.loadJobStats();

        expect(h.stats.jobStats.value).toEqual(h.payload);
    });
});
