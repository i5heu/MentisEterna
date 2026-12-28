(function (root) {
    "use strict";

    const shared = root.MentisClipper;
    const ext = root.browser ?? root.chrome;
    const browser = root.MentisClipperBrowser(ext, typeof root.browser !== "undefined");
    const form = document.getElementById("settings-form");
    const fields = {
        serverUrl: document.getElementById("server-url"),
        ingestToken: document.getElementById("ingest-token"),
        parentId: document.getElementById("parent-id"),
        tags: document.getElementById("tags"),
        openNote: document.getElementById("open-note"),
    };
    const saveButton = document.getElementById("save-settings");
    const status = document.getElementById("status");

    function showStatus(message, kind) {
        status.textContent = message;
        status.className = kind || "";
    }

    async function loadSettings() {
        const stored = await browser.storageGet(null);
        fields.serverUrl.value = stored.serverUrl || "";
        fields.ingestToken.value = stored.ingestToken || "";
        fields.parentId.value = stored.parentId || "";
        fields.tags.value = Array.isArray(stored.tags) ? stored.tags.join(", ") : stored.tags || "";
        fields.openNote.checked = stored.openNote !== false;
        if (stored.lastError) showStatus(`Last clip failed: ${stored.lastError}`, "error");
    }

    form.addEventListener("submit", async (event) => {
        event.preventDefault();
        saveButton.disabled = true;
        try {
            const settings = shared.parseSettings({
                serverUrl: fields.serverUrl.value,
                ingestToken: fields.ingestToken.value,
                parentId: fields.parentId.value,
                tags: fields.tags.value,
                openNote: fields.openNote.checked,
            });
            await browser.storageSet({
                serverUrl: settings.serverUrl,
                ingestToken: settings.ingestToken,
                parentId: settings.parentId,
                tags: settings.tags,
                openNote: settings.openNote,
                lastError: "",
            });
            showStatus("Settings saved.", "ok");
        } catch (error) {
            showStatus(error instanceof Error ? error.message : String(error), "error");
        } finally {
            saveButton.disabled = false;
        }
    });

    loadSettings().catch((error) => {
        showStatus(error instanceof Error ? error.message : String(error), "error");
    });
})(globalThis);
