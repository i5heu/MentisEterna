// extractID pulls just the leading numeric ID from a slug like "175:foo:bar"
export function extractID(slug) {
    if (!slug) return null;
    const id = parseInt(slug.split(":")[0], 10);
    return isNaN(id) || id <= 0 ? null : id;
}

// URL routing for the notes view.
//
// URL scheme:
//   /                                          → no selection
//   /note/175:this:is:a:example                → note 175 selected (titles for history only)
//   /note/175:this:is:a:example/thread/178:foo → note 175 with thread 178 in sidebar
//   /note/new                                  → compose a new note
// Only the numeric IDs are parsed on nav; titles are cosmetic.
export function useNoteUrlSync({
    token,
    notes,
    selected,
    threadNote,
    ancestors,
    threadAncestors,
    isMobile,
    fetchNote,
    selectNote,
    newNote,
    openThreadSidebar,
    closeThreadSidebar,
    confirmLeaveCurrentNote,
    closeLinkHintMode,
}) {
    // Build "id:ancestor:ancestor:self" slug for a note
    function notePath(note) {
        const chain = ancestors.value;
        let slug = String(note.id);
        for (const n of chain) {
            slug += ":" + (n.title || "Untitled").replace(/[/:]/g, "-");
        }
        return slug;
    }

    // Build "id:ancestor:ancestor:self" slug for the thread note
    function threadNotePath(note) {
        const chain = threadAncestors.value;
        let slug = String(note.id);
        for (const n of chain) {
            slug += ":" + (n.title || "Untitled").replace(/[/:]/g, "-");
        }
        return slug;
    }

    function buildURL() {
        let url = "/";
        if (selected.value) {
            if (selected.value.id) {
                url = `/note/${notePath(selected.value)}`;
            } else {
                url = "/note/new";
            }
        }
        if (threadNote.value) {
            url += `/thread/${threadNotePath(threadNote.value)}`;
        }
        return url;
    }

    function pushURL() {
        const url = buildURL();
        window.history.pushState({}, "", url);
    }

    function replaceURL() {
        const url = buildURL();
        window.history.replaceState({}, "", url);
    }

    // Find a note by id: in the loaded list first, else fetch it (and keep it
    // in the list so subsequent lookups are local).
    async function findOrFetchNote(id) {
        let note = notes.value.find((n) => n.id === id);
        if (!note) {
            try {
                note = await fetchNote(token.value, id);
                if (note && !notes.value.some((n) => n.id === note.id)) {
                    notes.value.push(note);
                }
            } catch {
                note = null;
            }
        }
        return note;
    }

    async function loadFromURL() {
        const path = location.pathname;
        // Match: /note/<slug>  or  /note/<slug>/thread/<slug>
        // Slugs: "new" or "123:title:title" — we only care about the numeric ID before any colon.
        const m = path.match(/^\/note\/([^/]+)(?:\/thread\/([^/]+))?\/?$/);
        if (!m) {
            const hadLocationState = Boolean(selected.value || threadNote.value);
            selected.value = null;
            closeThreadSidebar({ updateURL: false, skipDirtyCheck: true });
            if (hadLocationState) {
                replaceURL();
            }
            return;
        }

        const noteSlug = m[1];
        const threadSlug = m[2];

        // On mobile the thread sidebar is hidden, so a thread URL is treated as a
        // request to open the thread's target note as the main editor view.
        if (isMobile.value && threadSlug) {
            const tid = extractID(threadSlug);
            const tNote = await findOrFetchNote(tid);
            if (tNote) {
                await selectNote(tNote, { skipDirtyCheck: true, updateURL: false });
            }
            replaceURL();
            return;
        }

        // Handle /note/new
        if (noteSlug === "new") {
            if (!selected.value || selected.value.id !== null) {
                newNote(null, { skipDirtyCheck: true, updateURL: false });
            }
        } else {
            const id = extractID(noteSlug);
            if (!id) return;

            if (!selected.value || selected.value.id !== id) {
                const note = await findOrFetchNote(id);
                if (note) {
                    await selectNote(note, {
                        skipDirtyCheck: true,
                        updateURL: false,
                    });
                } else {
                    replaceURL();
                    return;
                }
            }
        }

        // Handle thread sidebar
        if (threadSlug) {
            const tid = extractID(threadSlug);
            if (tid) {
                if (!threadNote.value || threadNote.value.id !== tid) {
                    const tNote = await findOrFetchNote(tid);
                    if (tNote) {
                        await openThreadSidebar(tNote, {
                            updateURL: false,
                            skipDirtyCheck: true,
                        });
                    }
                }
            }
        } else {
            // Also cancel an open whose fetch is still in flight; threadNote is
            // null until that fetch resolves.
            closeThreadSidebar({ updateURL: false, skipDirtyCheck: true });
        }
    }

    function onPopstate() {
        closeLinkHintMode();
        if (!confirmLeaveCurrentNote()) {
            pushURL();
            return;
        }
        loadFromURL();
    }

    return { buildURL, pushURL, replaceURL, loadFromURL, onPopstate };
}
