import { catalogEntry } from "../shortcutCatalog.js";

// NotesView shortcut definitions. Static metadata comes from shortcutCatalog;
// reactive state and live handlers are injected by the view.
export function createNotesViewShortcutDefinitions({
    state,
    handlers,
    fetchNote,
    token,
    requestAnimationFrameFn,
    getSaveTarget = null,
}) {
    const saveTarget = () =>
        getSaveTarget?.() ||
        (state.threadEditNoteID.value != null ? "thread" : "main");

    return [
        {
            ...catalogEntry("show-shortcuts"),
            handler: () => handlers.toggleHotkeysHelp(),
        },
        {
            ...catalogEntry("show-link-hints"),
            enabled: () => Boolean(state.selected.value || state.threadNote.value),
            handler: () => handlers.toggleLinkHintMode(),
        },
        {
            ...catalogEntry("open-options"),
            handler: () => handlers.openOptions(),
        },
        {
            ...catalogEntry("new-note"),
            handler: () => handlers.newNote(),
        },
        {
            ...catalogEntry("focus-search"),
            handler: () => handlers.focusSearchInput(),
        },
        {
            ...catalogEntry("focus-note-title"),
            enabled: () => Boolean(state.selected.value) && state.isEditing.value,
            handler: () => handlers.focusNoteTitle(),
        },
        {
            ...catalogEntry("focus-note-body"),
            enabled: () => Boolean(state.selected.value) && state.isEditing.value,
            handler: () => handlers.focusBodyEditor(),
        },
        {
            ...catalogEntry("toggle-edit"),
            enabled: () => Boolean(state.selected.value),
            handler: () => {
                if (!state.selected.value) return;
                handlers.toggleEdit();
                if (state.isEditing.value) {
                    requestAnimationFrameFn(() => handlers.focusBodyEditor());
                }
            },
        },
        {
            ...catalogEntry("new-child-note"),
            enabled: () => Boolean(state.selected.value?.id),
            handler: () => handlers.newChildNote(),
        },
        {
            ...catalogEntry("attach-file"),
            enabled: () => Boolean(state.selected.value?.id),
            handler: () => handlers.onAttachFile(),
        },
        {
            ...catalogEntry("save-note"),
            enabled: () => {
                if (saveTarget() === "thread") {
                    return (
                        state.threadEditNoteID.value != null &&
                        state.threadDirty.value &&
                        !state.threadSaving.value
                    );
                }
                return Boolean(state.selected.value) && state.dirty.value && !state.saving.value;
            },
            handler: () => {
                const target = saveTarget();
                if (target === "thread") {
                    if (
                        state.threadEditNoteID.value != null &&
                        state.threadDirty.value &&
                        !state.threadSaving.value
                    ) {
                        handlers.save(target);
                    }
                    return;
                }
                if (state.dirty.value && state.selected.value) {
                    handlers.save(target);
                }
            },
        },
        {
            ...catalogEntry("toggle-history"),
            enabled: () => Boolean(state.selected.value?.id),
            handler: () => handlers.toggleHistory(),
        },
        {
            ...catalogEntry("toggle-pin"),
            enabled: () => Boolean(state.selected.value?.id),
            handler: () => handlers.togglePin(state.selected.value),
        },
        {
            ...catalogEntry("delete-note"),
            enabled: () => Boolean(state.selected.value?.id),
            handler: () => handlers.confirmDelete(),
        },
        {
            ...catalogEntry("focus-reply-title"),
            enabled: () => Boolean(state.selected.value),
            handler: () => handlers.focusReplyTitle(),
        },
        {
            ...catalogEntry("focus-reply-body"),
            enabled: () => Boolean(state.selected.value),
            handler: () => handlers.focusReplyBody(),
        },
        {
            ...catalogEntry("send-reply"),
            enabled: () => state.canSendReply.value,
            handler: () => handlers.sendReply(),
        },
        {
            ...catalogEntry("focus-thread-reply-title"),
            enabled: () => Boolean(state.threadNote.value),
            handler: () => handlers.focusThreadReplyTitle(),
        },
        {
            ...catalogEntry("focus-thread-reply-body"),
            enabled: () => Boolean(state.threadNote.value),
            handler: () => handlers.focusThreadReplyBody(),
        },
        {
            ...catalogEntry("close-thread"),
            enabled: () => Boolean(state.threadNote.value),
            handler: () => handlers.closeThreadSidebar(),
        },
        {
            ...catalogEntry("open-thread-main-view"),
            enabled: () => Boolean(state.threadNote.value),
            handler: () => {
                if (state.threadNote.value) handlers.selectNote(state.threadNote.value);
            },
        },
        {
            ...catalogEntry("send-thread-reply"),
            enabled: () => state.canSendThreadReply.value,
            handler: () => handlers.sendThreadReply(),
        },
        {
            ...catalogEntry("open-parent"),
            enabled: () => Boolean(state.selected.value?.parent_id),
            handler: async () => {
                const parentId = state.selected.value?.parent_id;
                if (!parentId) return;
                let parent = state.notes.value.find((n) => n.id === parentId);
                if (!parent) {
                    try {
                        parent = await fetchNote(token.value, parentId);
                    } catch {
                        return;
                    }
                }
                if (parent) handlers.selectNote(parent);
            },
        },
        {
            ...catalogEntry("cancel-delete"),
            visible: () => state.showDeleteModal.value,
            enabled: () => !state.deleting.value,
            handler: () => {
                state.showDeleteModal.value = false;
            },
        },
        {
            ...catalogEntry("confirm-delete"),
            visible: () => state.showDeleteModal.value,
            enabled: () => !state.deleting.value,
            handler: () => handlers.doDelete(),
        },
        {
            ...catalogEntry("sidebar-up"),
            handler: (event) => handlers.handleArrowShortcut(event),
        },
        {
            ...catalogEntry("sidebar-down"),
            handler: (event) => handlers.handleArrowShortcut(event),
        },
        {
            ...catalogEntry("sidebar-open"),
            handler: (event) => handlers.handleEnterShortcut(event),
        },
        {
            ...catalogEntry("close-context"),
            handler: (event) => handlers.handleEscapeShortcut(event),
        },
    ];
}
