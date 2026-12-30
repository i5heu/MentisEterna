import { getCurrentScope, isRef, nextTick, onScopeDispose, watch } from "vue";

function isObject(value) {
    return value !== null && typeof value === "object";
}

// Note-type payloads are JSON-like. Snapshots are cloned before they are
// retained so an in-place prop edit cannot rewrite the comparison baseline.
function cloneData(value) {
    if (Array.isArray(value)) return value.map(cloneData);
    if (value instanceof Date) return new Date(value.getTime());
    if (!isObject(value)) return value;
    const copy = {};
    for (const [key, child] of Object.entries(value)) {
        copy[key] = cloneData(child);
    }
    return copy;
}

function deepEqual(left, right) {
    if (!isObject(left) || !isObject(right)) return Object.is(left, right);
    if (left instanceof Date || right instanceof Date) {
        return (
            left instanceof Date &&
            right instanceof Date &&
            left.getTime() === right.getTime()
        );
    }
    if (Array.isArray(left) || Array.isArray(right)) {
        if (!Array.isArray(left) || !Array.isArray(right)) return false;
        if (left.length !== right.length) return false;
        return left.every((value, index) => deepEqual(value, right[index]));
    }

    const leftKeys = Object.keys(left);
    const rightKeys = Object.keys(right);
    if (leftKeys.length !== rightKeys.length) return false;
    return leftKeys.every(
        (key) =>
            Object.prototype.hasOwnProperty.call(right, key) &&
            deepEqual(left[key], right[key]),
    );
}

/**
 * Synchronize a note-type's local editable draft with its parent.
 *
 * Contract:
 * - Hydrate unconditionally when `props.note.id` changes. Note identity, not
 *   payload inequality, decides when a different note's draft is installed.
 * - Watch the supplied local sources deeply and emit `update:customData` for
 *   semantic local edits. `serialize` defines the exact public payload shape.
 * - Re-read external data when `customData` or `uiSchema` changes. Compare
 *   canonical deep snapshots, never object identity: the renderer creates a
 *   fresh merged object on every recompute.
 * - Suppress hydration's own local-watcher echo and recognize the parent's
 *   echo of an emitted payload by value. Genuine external changes hydrate
 *   without emitting; a local edit made reentrantly during hydration survives
 *   and is emitted after hydration finishes.
 *
 * Options:
 * - `draft`: optional ref/reactive draft. By default it supplies the local
 *   watch source, reader, and writer.
 * - `sources`, `readDraft`, `applyDraft`: adapters for components that keep
 *   several refs instead of one draft object.
 * - `normalize(raw, context)`: return a fresh, detached local draft. Context
 *   contains `reason` (`note`, `external`, or `emit`), `noteID`,
 *   `previousNoteID`, and `currentDraft`. `currentDraft` is null for note
 *   changes, allowing write-only/local-only fields to be preserved on external
 *   updates but reset on note switches.
 * - `snapshot(draft)`: canonical value used for deep comparisons. Omit
 *   ephemeral UI state (for example row keys), but include local-only fields
 *   whose edits must still emit.
 * - `serialize(draft)`: return the unchanged persisted/emitted payload.
 * - `resolveExternal(config, props)`: optional external-channel adapter. The
 *   default uses `customData` as-is because NoteTypeRenderer has already
 *   merged derived view data under config. Supply an adapter only for a
 *   component that receives separate, unmerged channels.
 * - `shouldEmit()`: optional guard for automatic local-edit emissions.
 * - `syncEventName`: optional persisted-action event (for example
 *   `syncCustomData`) exposed through the returned `emitSync()`.
 */
export function useNoteTypeSync(props, emit, options = {}) {
    const {
        draft = null,
        normalize = cloneData,
        serialize = cloneData,
        snapshot = cloneData,
        resolveExternal = (config) => config,
        shouldEmit = () => true,
        onHydrate = null,
        syncEventName = null,
    } = options;

    const readDraft =
        options.readDraft ||
        (() => (isRef(draft) ? draft.value : draft));
    const applyDraft =
        options.applyDraft ||
        ((next) => {
            if (isRef(draft)) {
                draft.value = next;
                return;
            }
            if (!isObject(draft)) {
                throw new Error(
                    "useNoteTypeSync requires a draft or readDraft/applyDraft adapters",
                );
            }
            for (const key of Object.keys(draft)) delete draft[key];
            if (isObject(next)) Object.assign(draft, next);
        });

    const configuredSources = options.sources || (draft ? [draft] : []);
    const localSources = Array.isArray(configuredSources)
        ? configuredSources
        : [configuredSources];
    if (localSources.length === 0) {
        throw new Error("useNoteTypeSync requires at least one local source");
    }

    let hydrating = false;
    let hasLastLocal = false;
    let hasLastExternal = false;
    let hasLastEmitted = false;
    let lastLocal = null;
    let lastExternal = null;
    let lastEmitted = null;
    let echoVersion = 0;

    function contextFor(reason, previousNoteID = undefined) {
        return {
            reason,
            noteID: props.note?.id,
            previousNoteID,
            // A different note must never inherit write-only fields or other
            // local-only state from the note that was previously open.
            currentDraft: reason === "note" ? null : readDraft(),
        };
    }

    function normalizeExternal(raw, reason, previousNoteID = undefined) {
        const context = contextFor(reason, previousNoteID);
        // Normalizers normally return fresh objects already. Cloning here also
        // makes the default identity-style adapter safe from in-place prop
        // mutations and keeps local state detached from the parent channel.
        const normalized = cloneData(normalize(raw, context));
        return {
            normalized,
            canonical: cloneData(snapshot(normalized)),
            context,
        };
    }

    function clearEmittedEcho() {
        // Invalidate both the value and any pending flush-boundary expiry.
        echoVersion += 1;
        hasLastEmitted = false;
        lastEmitted = null;
    }

    function armEchoExpiration() {
        const version = ++echoVersion;
        // A parent echo is expected in the same Vue flush (or the immediately
        // following render). Do not let an emission with no listener remain a
        // permanent shortcut for a later, genuinely external payload.
        nextTick(() => {
            if (version !== echoVersion) return;
            hasLastEmitted = false;
            lastEmitted = null;
        });
    }

    function emitPayload(eventName, { force = false } = {}) {
        if (hydrating) return false;
        if (!force && !shouldEmit()) return false;

        const currentDraft = readDraft();
        const localCanonical = cloneData(snapshot(currentDraft));
        if (!force && hasLastLocal && deepEqual(localCanonical, lastLocal)) {
            return false;
        }

        const payload = serialize(currentDraft);
        // Canonicalize the payload through the same external adapter as the
        // parent echo. This covers trimming/omitted fields and view+config
        // merges without comparing object references.
        const emitted = normalizeExternal(
            resolveExternal(payload, props),
            "emit",
        ).canonical;

        // Record both baselines before emitting: a parent may answer
        // synchronously, and the echo must already be recognizable.
        lastLocal = localCanonical;
        hasLastLocal = true;
        lastEmitted = emitted;
        hasLastEmitted = true;
        armEchoExpiration();
        emit(eventName, payload);
        return true;
    }

    function emitUpdate({ force = false } = {}) {
        return emitPayload("update:customData", { force });
    }

    function emitSync() {
        if (!syncEventName) {
            throw new Error("useNoteTypeSync syncEventName is not configured");
        }
        return emitPayload(syncEventName, { force: true });
    }

    function applyNormalized(normalized, canonical, context) {
        hydrating = true;
        try {
            applyDraft(normalized, context);
            if (onHydrate) onHydrate(readDraft(), context);
        } finally {
            hydrating = false;
        }

        // The local watcher is pre-flushed, so it runs after this baseline is
        // installed. Hydration itself is therefore silent. If application code
        // made a reentrant local edit, the final draft differs from the target
        // and this emits that edit once instead of swallowing it.
        lastLocal = cloneData(canonical);
        hasLastLocal = true;
        const finalCanonical = cloneData(snapshot(readDraft()));
        if (!deepEqual(finalCanonical, canonical)) emitUpdate();
    }

    function hydrateNote(previousNoteID = undefined) {
        clearEmittedEcho();
        const external = normalizeExternal(
            resolveExternal(props.customData, props),
            "note",
            previousNoteID,
        );
        lastExternal = cloneData(external.canonical);
        hasLastExternal = true;
        applyNormalized(
            external.normalized,
            external.canonical,
            external.context,
        );
    }

    function acceptExternal() {
        if (hydrating) return;
        const external = normalizeExternal(
            resolveExternal(props.customData, props),
            "external",
        );
        const currentCanonical = cloneData(snapshot(readDraft()));

        const isParentEcho =
            hasLastEmitted && deepEqual(external.canonical, lastEmitted);
        const isSameExternal =
            hasLastExternal && deepEqual(external.canonical, lastExternal);
        const isAlreadyLocal = deepEqual(external.canonical, currentCanonical);

        // One emitted payload can produce more than one fresh renderer object.
        // Retain the newest external baseline after the first echo so subsequent
        // identical recomputes are also no-ops.
        clearEmittedEcho();
        lastExternal = cloneData(external.canonical);
        hasLastExternal = true;

        if (isParentEcho || isSameExternal || isAlreadyLocal) return;
        applyNormalized(
            external.normalized,
            external.canonical,
            external.context,
        );
    }

    const stopWatchers = [];
    function stop() {
        clearEmittedEcho();
        for (const stopWatcher of stopWatchers.splice(0)) stopWatcher();
    }

    // Create the local watcher first: even the immediate note hydration is
    // covered by the same baseline/deduplication path as later hydrations.
    stopWatchers.push(
        watch(localSources, () => emitUpdate(), { deep: true }),
    );
    stopWatchers.push(
        watch(
            () => props.note?.id,
            (_noteID, previousNoteID) => hydrateNote(previousNoteID),
            { immediate: true },
        ),
    );
    stopWatchers.push(
        watch(
            [() => props.customData, () => props.uiSchema],
            acceptExternal,
            { deep: true },
        ),
    );

    if (getCurrentScope()) onScopeDispose(stop);

    return {
        getDraft: readDraft,
        emitUpdate,
        emitSync,
        stop,
    };
}
