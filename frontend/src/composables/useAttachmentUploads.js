export function escapeMarkdownLabel(text) {
    return String(text || "")
        .replace(/\\/g, "\\\\")
        .replace(/\[/g, "\\[")
        .replace(/\]/g, "\\]");
}

export function replaceUploadPlaceholderInText(
    body,
    placeholderToken,
    markdown,
) {
    if (
        typeof body !== "string" ||
        !placeholderToken ||
        !markdown ||
        !body.includes(`__upload__:${placeholderToken}`)
    ) {
        return body;
    }
    const escaped = placeholderToken.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    const re = new RegExp(`!\\[.*?\\]\\(__upload__:${escaped}\\)`, "g");
    return body.replace(re, markdown);
}

// File-attachment handling for the note editor: the attach modal trigger,
// drag-drop + paste inline uploads (placeholder markdown → real URL), and
// attachment removal.
export function useAttachmentUploads({
    token,
    selected,
    threadNote,
    editBody,
    saving,
    saveError,
    showUploadModal,
    ensureSelectedNoteSaved,
    saveReplacedPlaceholder,
    insertAtCursor,
    enqueueMultipleInline,
    deleteAttachment,
}) {
    function addAttachmentIfNewToNote(note, file) {
        if (!note || !file) return;
        if (!Array.isArray(note.attachments)) {
            note.attachments = [];
        }
        if (!note.attachments.some((attachment) => attachment.id === file.id)) {
            note.attachments.push(file);
        }
    }

    // An inline upload finished: swap the placeholder link for the real
    // markdown in both the main editor and the thread note (if it matches).
    function applyInlineUploadResolution(resolution) {
        const noteID = Number(resolution?.note_id || 0);
        const placeholderToken = resolution?.placeholder_token || "";
        const markdown = resolution?.markdown || "";
        if (!noteID || !placeholderToken || !markdown) {
            return;
        }

        if (selected.value?.id === noteID) {
            selected.value.body = replaceUploadPlaceholderInText(
                selected.value.body || "",
                placeholderToken,
                markdown,
            );
            editBody.value = replaceUploadPlaceholderInText(
                editBody.value || "",
                placeholderToken,
                markdown,
            );
            addAttachmentIfNewToNote(selected.value, resolution.file);
        }

        if (threadNote.value?.id === noteID) {
            threadNote.value.body = replaceUploadPlaceholderInText(
                threadNote.value.body || "",
                placeholderToken,
                markdown,
            );
            addAttachmentIfNewToNote(threadNote.value, resolution.file);
        }
    }

    async function onAttachFile() {
        try {
            await ensureSelectedNoteSaved();
        } catch (e) {
            saveError.value = e.message;
            return;
        }
        showUploadModal.value = true;
    }

    function onChunkedUploadComplete(result) {
        if (!selected.value) return;
        addAttachmentIfNew(result?.file);
    }

    function addAttachmentIfNew(file) {
        // Avoid duplicates — a save between upload completion and this callback
        // may have already populated attachments from the server.
        addAttachmentIfNewToNote(selected.value, file);
    }

    async function removeAttachment(file) {
        try {
            await deleteAttachment(token.value, selected.value.id, file.id);
            selected.value.attachments = selected.value.attachments.filter(
                (f) => f.id !== file.id,
            );
        } catch (e) {
            saveError.value = e.message;
        }
    }

    // Shared inline-upload pipeline for drop + paste: save the note first,
    // enqueue uploads, insert placeholder links immediately, then swap each
    // placeholder for the real markdown when its upload completes.
    async function enqueueInlineUploads(files) {
        try {
            await ensureSelectedNoteSaved();
        } catch (err) {
            saveError.value = err.message;
            return null;
        }
        const noteID = selected.value.id;
        const fileArray = Array.from(files);
        const uploadIDs = enqueueMultipleInline(
            fileArray,
            noteID,
            token.value,
            {
                onComplete: (result) => {
                    if (result && result.markdown) {
                        // Replace the placeholder with the real markdown.
                        if (result._placeholderToken) {
                            const escaped = result._placeholderToken.replace(
                                /[.*+?^${}()|[\]\\]/g,
                                "\\$&",
                            );
                            const re = new RegExp(
                                `!\\[.*?\\]\\(__upload__:${escaped}\\)`,
                                "g",
                            );
                            if (re.test(editBody.value)) {
                                editBody.value = editBody.value.replace(
                                    re,
                                    result.markdown,
                                );
                                // Auto-save to persist the real URL on the server.
                                // Only if this note is still selected and not being
                                // edited by the user for other changes.
                                if (selected.value?.id === noteID && !saving.value) {
                                    saveReplacedPlaceholder();
                                }
                                return;
                            }
                        }
                        // Fallback: placeholder not found — append the markdown
                        insertAtCursor("\n" + result.markdown);
                    }
                    addAttachmentIfNew(result?.file);
                },
            },
        );
        // Insert placeholder markdown links immediately.
        for (let i = 0; i < fileArray.length && i < uploadIDs.length; i++) {
            const placeholderMd = `![${escapeMarkdownLabel(fileArray[i].name)}](__upload__:${uploadIDs[i]})`;
            insertAtCursor((i > 0 ? "\n" : "") + placeholderMd);
        }
        return true;
    }

    async function onBodyDrop(e) {
        const files = e.dataTransfer.files;
        if (!files || files.length === 0) return;
        await enqueueInlineUploads(files);
    }

    async function onBodyPaste(e) {
        const items = e.clipboardData?.items;
        if (!items) return;

        const files = [];
        for (let i = 0; i < items.length; i++) {
            const item = items[i];
            if (item.kind === "file") {
                const file = item.getAsFile();
                if (file) files.push(file);
            }
        }
        if (files.length === 0) return;

        // If there are text items too, let the default paste handle the text.
        // We prevent default only for the file items so text still pastes normally.
        const hasText = Array.from(items).some((item) => item.kind === "string");
        if (!hasText) {
            e.preventDefault();
        }

        await enqueueInlineUploads(files);
    }

    return {
        onAttachFile,
        onChunkedUploadComplete,
        onBodyDrop,
        onBodyPaste,
        addAttachmentIfNew,
        removeAttachment,
        applyInlineUploadResolution,
    };
}
