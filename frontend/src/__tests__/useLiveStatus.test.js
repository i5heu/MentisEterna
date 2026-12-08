import { jest } from "@jest/globals";

// The composable is a thin shim over the live event bus's status refs — the
// historical ws* names are kept because templates bind them directly. The
// bus is a module-level singleton, so each test gets a FRESH module pair
// (composable + mocked bus) via jest.resetModules() + lazy `require` — both
// required within the same reset window so they share one mock instance.

jest.mock("../liveEvents.js", () => ({
    liveConnected: { value: false },
    liveLatency: { value: null },
    liveLatencyDetail: { value: null },
}));

function fresh() {
    jest.resetModules();
    return {
        composable: require("../composables/useLiveStatus.js"),
        bus: require("../liveEvents.js"),
    };
}

describe("useLiveStatus", () => {
    test("re-exports the bus status refs under the historical ws* names", () => {
        const { composable, bus } = fresh();
        const { wsConnected, wsLatency, wsLatencyDetail } =
            composable.useLiveStatus();

        expect(wsConnected).toBe(bus.liveConnected);
        expect(wsLatency).toBe(bus.liveLatency);
        expect(wsLatencyDetail).toBe(bus.liveLatencyDetail);
    });

    test("every call returns the same shared refs (one truth per page)", () => {
        const { composable } = fresh();
        const a = composable.useLiveStatus();
        const b = composable.useLiveStatus();
        expect(a.wsConnected).toBe(b.wsConnected);
        expect(a.wsLatency).toBe(b.wsLatency);
        expect(a.wsLatencyDetail).toBe(b.wsLatencyDetail);
    });
});
