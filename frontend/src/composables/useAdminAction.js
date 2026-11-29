import { reactive, ref } from "vue";

// One busy/err/ok triplet for an admin/maintenance action (OptionsView).
//
// run(fn, opts) resets err/ok, flips busy, awaits fn:
//   - fn's resolved value is returned to the caller — payload actions keep
//     their own status ref and assign it from the result
//   - a resolved STRING lands in `ok` (the success message shown in the
//     UI); okTtlMs re-clears it after that many milliseconds
//   - a thrown error lands in `err` (mapError to customize, else
//     e.message || errorMessage); the promise never rejects
//
// API functions are injected by the caller via the fn argument — the
// composable itself never imports the api module (repo convention).
export function useAdminAction({ fallbackError = "Request failed" } = {}) {
    const busy = ref(false);
    const err = ref("");
    const ok = ref("");
    let okTimer = null;

    // reset clears the transient state (used before each run; call directly
    // to dismiss a message without running anything).
    function reset() {
        if (okTimer) {
            clearTimeout(okTimer);
            okTimer = null;
        }
        err.value = "";
        ok.value = "";
    }

    async function run(fn, { errorMessage = fallbackError, mapError, okTtlMs = 0 } = {}) {
        if (busy.value) {
            return undefined;
        }
        reset();
        busy.value = true;
        try {
            const result = await fn();
            if (typeof result === "string" && result) {
                ok.value = result;
                if (okTtlMs > 0) {
                    okTimer = setTimeout(() => {
                        ok.value = "";
                    }, okTtlMs);
                }
            }
            return result;
        } catch (e) {
            err.value = mapError ? mapError(e) : e?.message || errorMessage;
            return undefined;
        } finally {
            busy.value = false;
        }
    }

    // reactive() so consumers read `action.busy` / `action.err` / `action.ok`
    // WITHOUT .value — in templates AND in script. A plain object would keep
    // the refs nested and Vue never auto-unwraps those, so template bindings
    // like `:disabled="action.busy"` would be permanently truthy (this exact
    // bug shipped once and was caught by the headless-Chrome E2E harness).
    return reactive({ busy, err, ok, run, reset });
}
