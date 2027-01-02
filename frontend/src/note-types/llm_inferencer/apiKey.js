/**
 * Clear the server-side API key and reconcile local state without dirtying the
 * note. The view ref is replaced, never mutated, because it may point at a
 * parent-owned props object.
 */
export async function clearStoredApiKey({ runAction, draft, view, sync }) {
    const result = await runAction("clear_api_key", {});
    if (!result) return false;

    draft.api_key = "";
    draft.api_key_set = false;
    if (view.value) {
        view.value = { ...view.value, api_key_set: false };
    }
    // The action already persisted the change. This updates the parent draft
    // through syncCustomData and installs the kernel's echo/dedup baseline.
    sync.emitSync();
    return true;
}

/**
 * Clear the nested jev block's server-side key (the clear_jev_key action) and
 * reconcile local state exactly like clearStoredApiKey does for the chat key:
 * the draft's write-only fields reset, the view ref is replaced (never
 * mutated — it may point at a parent-owned props object), and the change is
 * synced without dirtying the note. base_url/model stay untouched.
 */
export async function clearStoredJevKey({ runAction, draft, view, sync }) {
    const result = await runAction("clear_jev_key", {});
    if (!result) return false;

    draft.jev.api_key = "";
    draft.jev.api_key_set = false;
    if (view.value?.jev) {
        view.value = {
            ...view.value,
            jev: { ...view.value.jev, key_set: false },
        };
    }
    // The action already persisted the change. This updates the parent draft
    // through syncCustomData and installs the kernel's echo/dedup baseline.
    sync.emitSync();
    return true;
}
