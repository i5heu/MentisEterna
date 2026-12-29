<template>
    <div class="thread-inline-editor">
        <input
            v-model="title"
            class="thread-edit-title"
            aria-label="Note title"
            :disabled="saving"
            @keydown.enter.ctrl.exact="save"
            @keydown.enter.meta.exact="save"
        />
        <textarea
            v-model="body"
            class="thread-edit-body"
            aria-label="Note body"
            rows="6"
            :disabled="saving"
            @keydown.enter.ctrl.exact="save"
            @keydown.enter.meta.exact="save"
        />
        <div
            v-if="editingElsewhere"
            class="thread-edit-conflict"
            role="status"
        >
            Another device is editing this note. Saving may overwrite its changes.
        </div>
        <div v-if="error" class="thread-edit-error" role="alert">{{ error }}</div>
        <div class="thread-edit-actions">
            <button class="btn-primary btn-sm" :disabled="saving" @click="save">
                {{ saving ? "Saving…" : "Save" }}
            </button>
            <button class="btn-ghost btn-sm" :disabled="saving" @click="cancel">
                Cancel
            </button>
        </div>
    </div>
</template>

<script setup>
const props = defineProps({
    saving: { type: Boolean, default: false },
    error: { type: String, default: "" },
    editingElsewhere: { type: Boolean, default: false },
});
const emit = defineEmits(["save", "cancel"]);
const title = defineModel("title", { type: String, default: "" });
const body = defineModel("body", { type: String, default: "" });

function save() {
    if (!props.saving) emit("save");
}

function cancel() {
    if (!props.saving) emit("cancel");
}
</script>

<style scoped>
.thread-inline-editor {
    display: flex;
    flex-direction: column;
    gap: 0.45rem;
    margin: 0.45rem 0;
}

.thread-edit-title,
.thread-edit-body {
    width: 100%;
    box-sizing: border-box;
    border: 1px solid var(--border-color);
    border-radius: 3px;
    background: var(--html-bg);
    color: var(--font-color);
    font: inherit;
    padding: 0.45rem 0.55rem;
}

.thread-edit-title:focus,
.thread-edit-body:focus {
    outline: none;
    border-color: var(--accent-teal);
}

.thread-edit-body {
    min-height: 7rem;
    resize: vertical;
    line-height: 1.45;
}

.thread-edit-conflict,
.thread-edit-error {
    color: var(--accent-amber);
    font-size: 0.75rem;
    line-height: 1.4;
}

.thread-edit-actions {
    display: flex;
    gap: 0.4rem;
}

@media (max-width: 767px) {
    .thread-edit-title,
    .thread-edit-body {
        font-size: 16px;
    }

    .thread-edit-actions .btn-sm {
        min-height: 40px;
    }
}
</style>
