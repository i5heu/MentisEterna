import { useAdminAction } from "../composables/useAdminAction.js";

describe("useAdminAction", () => {
    test("run resolves: returns the value, busy flips and restores", async () => {
        const action = useAdminAction();
        expect(action.busy.value).toBe(false);

        const promise = action.run(async () => {
            expect(action.busy.value).toBe(true);
            return "queued";
        });
        const result = await promise;
        expect(result).toBe("queued");
        expect(action.busy.value).toBe(false);
        expect(action.err.value).toBe("");
        expect(action.ok.value).toBe("queued");
    });

    test("a resolved string becomes the ok message", async () => {
        const action = useAdminAction();
        await action.run(async () => "Backup queued");
        expect(action.ok.value).toBe("Backup queued");
        expect(action.err.value).toBe("");
    });

    test("non-string results leave ok empty and are returned", async () => {
        const action = useAdminAction();
        const payload = { connected: true };
        const result = await action.run(async () => payload);
        expect(result).toBe(payload);
        expect(action.ok.value).toBe("");
    });

    test("rejection lands in err, never rejects, returns undefined", async () => {
        const action = useAdminAction({ fallbackError: "Backup failed" });
        const result = await action.run(async () => {
            throw new Error("boom");
        });
        expect(result).toBeUndefined();
        expect(action.err.value).toBe("boom");
        expect(action.busy.value).toBe(false);
    });

    test("rejection without message uses the fallback error", async () => {
        const action = useAdminAction({ fallbackError: "Backup failed" });
        await action.run(async () => {
            throw new Error("");
        });
        expect(action.err.value).toBe("Backup failed");
    });

    test("mapError customizes the error message", async () => {
        const action = useAdminAction();
        const err = new Error("NotAllowed");
        err.name = "NotAllowedError";
        await action.run(
            async () => {
                throw err;
            },
            { mapError: (e) => (e.name === "NotAllowedError" ? "Cancelled." : e.message) },
        );
        expect(action.err.value).toBe("Cancelled.");
    });

    test("okTtlMs re-clears the ok message", async () => {
        jest.useFakeTimers();
        const action = useAdminAction();
        const p = action.run(async () => "queued", { okTtlMs: 1000 });
        await p;
        expect(action.ok.value).toBe("queued");
        jest.advanceTimersByTime(1000);
        expect(action.ok.value).toBe("");
        jest.useRealTimers();
    });

    test("a second run during a busy run is ignored", async () => {
        const action = useAdminAction();
        let firstDone = false;
        const first = action.run(async () => {
            await new Promise((r) => setTimeout(r, 10));
            firstDone = true;
            return "first";
        });
        const second = await action.run(async () => "second");
        expect(second).toBeUndefined();
        expect(await first).toBe("first");
        expect(firstDone).toBe(true);
    });

    test("run resets err/ok from the previous round", async () => {
        const action = useAdminAction();
        await action.run(async () => "done");
        expect(action.ok.value).toBe("done");
        await action.run(async () => {
            throw new Error("nope");
        });
        expect(action.ok.value).toBe("");
        expect(action.err.value).toBe("nope");
        await action.run(async () => "again");
        expect(action.err.value).toBe("");
    });

    test("reset clears err/ok and cancels a pending ok timer", async () => {
        jest.useFakeTimers();
        const action = useAdminAction();
        await action.run(async () => "queued", { okTtlMs: 1000 });
        action.reset();
        expect(action.ok.value).toBe("");
        jest.advanceTimersByTime(5000);
        expect(action.ok.value).toBe("");
        jest.useRealTimers();
    });
});
