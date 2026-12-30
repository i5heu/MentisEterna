<template>
    <div class="modal-overlay" @click.self="closeTeleportModal">
        <div class="teleport-modal">
            <div class="modal-header">
                <h2>Device Teleport</h2>
                <button
                    class="btn-ghost modal-close-btn"
                    @click="closeTeleportModal"
                >
                    ✕
                </button>
            </div>
            <div class="modal-body">
                <p v-if="!peers.length" class="teleport-empty">
                    No paired devices yet — open Settings → Devices &amp; Teleport
                    to pair this browser with your other devices.
                </p>

                <!-- Paired devices -->
                <div v-if="peers.length" class="device-card">
                    <div class="device-card-header">
                        <span class="device-card-title">Paired devices</span>
                    </div>
                    <div
                        v-for="peer in peers"
                        :key="peer.id"
                        class="peer-row"
                    >
                        <span
                            class="peer-status-dot"
                            :class="
                                onlinePeerIds.has(peer.id)
                                    ? 'peer-online'
                                    : 'peer-offline'
                            "
                            :title="
                                onlinePeerIds.has(peer.id)
                                    ? 'Online'
                                    : 'Offline — sends are queued and delivered when it reconnects'
                            "
                        ></span>
                        <span class="peer-name">{{
                            peer.name || "Device"
                        }}</span>
                        <span
                            v-if="queuedCounts[peer.id]"
                            class="peer-queued-badge"
                            title="Messages waiting in the server queue for this device"
                            >{{ queuedCounts[peer.id] }} queued</span
                        >
                        <code class="peer-fp">{{
                            shortFingerprint(peer.id)
                        }}</code>
                        <button
                            class="btn-ghost peer-remove"
                            @click="removePaired(peer.id)"
                        >
                            Remove
                        </button>
                    </div>
                </div>

                <!-- Teleport: send (works for offline peers too — the server
                     queues and delivers on the peer's next hello) -->
                <div v-if="peers.length" class="device-card">
                    <div class="device-card-header">
                        <span class="device-card-title">Send to device</span>
                    </div>
                    <div
                        v-for="peer in peers"
                        :key="peer.id"
                        class="teleport-peer"
                    >
                        <div class="teleport-peer-header">
                            <span class="peer-name">{{
                                peer.name || "Device"
                            }}</span>
                            <span class="teleport-queue-hint">{{
                                onlinePeerIds.has(peer.id)
                                    ? "online"
                                    : "offline — will queue"
                            }}</span>
                            <span
                                v-if="progress[peer.id]"
                                class="teleport-progress"
                                >{{ progress[peer.id] }}</span
                            >
                        </div>
                        <textarea
                            v-model="textDrafts[peer.id]"
                            class="teleport-text"
                            rows="2"
                            placeholder="Message text…"
                        ></textarea>
                        <div class="device-actions">
                            <button
                                class="btn-ghost"
                                :disabled="sendingTo[peer.id]"
                                @click="sendTextTo(peer)"
                            >
                                Send text
                            </button>
                            <button
                                class="btn-ghost"
                                :disabled="sendingTo[peer.id]"
                                @click="pickFileFor(peer)"
                            >
                                Send file…
                            </button>
                        </div>
                        <p v-if="sendErrs[peer.id]" class="msg-error">{{
                            sendErrs[peer.id]
                        }}</p>
                    </div>
                    <input
                        ref="fileInput"
                        type="file"
                        class="hidden-file-input"
                        @change="fileChosen"
                    />
                </div>

                <!-- Incoming -->
                <div v-if="incomingItems.length" class="device-card">
                    <div class="device-card-header">
                        <span class="device-card-title">Incoming</span>
                    </div>
                    <div
                        v-for="(item, idx) in incomingItems"
                        :key="idx"
                        class="incoming-item"
                        :class="{ 'incoming-new': idx === 0 }"
                    >
                        <div class="incoming-head">
                            <span class="incoming-kind">{{
                                item.kind === "file" ? "File" : "Text"
                            }}</span>
                            <span class="peer-name">{{
                                item.kind === "file"
                                    ? item.name
                                    : "Text message"
                            }}</span>
                            <span class="incoming-meta">{{
                                item.kind === "file"
                                    ? formatBytes(item.size)
                                    : item.size + " chars"
                            }}</span>
                        </div>
                        <pre v-if="item.kind === 'text'" class="incoming-text">{{
                            item.text
                        }}</pre>
                        <div class="device-actions">
                            <button
                                v-if="item.kind === 'text'"
                                class="btn-ghost"
                                @click="copyIncoming(item)"
                            >
                                Copy
                            </button>
                            <button
                                v-if="item.kind === 'file'"
                                class="btn-ghost"
                                @click="downloadIncoming(item)"
                            >
                                Download
                            </button>
                        </div>
                    </div>
                </div>
            </div>
        </div>
    </div>
</template>

<script setup>
import { onMounted, onUnmounted, reactive, ref } from "vue";
import { onDevicePresence, sendDeviceHello } from "../liveEvents.js";
import { getOrCreateDevice, listPeers, removePeer } from "../device/store.js";
import {
    closeTeleportModal,
    sendFile,
    sendText,
    setIncomingHandler,
    setProgressHandler,
} from "../device/teleport.js";

const peers = ref([]);
const onlinePeerIds = ref(new Set());
const queuedCounts = reactive({});
const textDrafts = reactive({});
const sendingTo = reactive({});
const progress = reactive({});
const sendErrs = reactive({});
const incomingItems = ref([]);
const fileInput = ref(null);
let pendingFilePeer = null;

function shortFingerprint(id) {
    if (!id) return "";
    return id.slice(0, 8) + "…" + id.slice(-8);
}

function refreshPeers() {
    peers.value = listPeers();
}

function formatBytes(bytes) {
    if (bytes == null || bytes < 0) return "N/A";
    if (bytes === 0) return "0 B";
    const units = ["B", "KB", "MB", "GB", "TB"];
    const i = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1);
    const val = bytes / Math.pow(1024, i);
    return val.toFixed(val < 10 ? 1 : 0) + " " + units[i];
}

function removePaired(id) {
    removePeer(id);
    const next = new Set(onlinePeerIds.value);
    next.delete(id);
    onlinePeerIds.value = next;
    refreshPeers();
}

// Outcome copy from the per-chunk delivery summary: fully delivered, fully
// queued (peer offline), or a mix (peer went offline mid-transfer).
function describeOutcome(summary) {
    if (!summary) {
        return "Sent.";
    }
    if (summary.queued === 0) {
        return "Delivered.";
    }
    if (summary.delivered === 0) {
        return `Queued (${summary.queued} chunk${summary.queued === 1 ? "" : "s"}) — delivers when the device reconnects (within ~15 min).`;
    }
    return `Partly delivered, ${summary.queued} chunk${summary.queued === 1 ? "" : "s"} queued for reconnect (within ~15 min).`;
}

async function sendTextTo(peer) {
    sendingTo[peer.id] = true;
    sendErrs[peer.id] = "";
    progress[peer.id] = "";
    try {
        const summary = await sendText(peer, textDrafts[peer.id] || "");
        textDrafts[peer.id] = "";
        progress[peer.id] = describeOutcome(summary);
    } catch (e) {
        sendErrs[peer.id] = e.message || "Send failed";
    } finally {
        sendingTo[peer.id] = false;
    }
}

function pickFileFor(peer) {
    pendingFilePeer = peer;
    if (fileInput.value) {
        fileInput.value.value = "";
        fileInput.value.click();
    }
}

async function fileChosen(event) {
    const file = event.target.files && event.target.files[0];
    if (fileInput.value) {
        fileInput.value.value = "";
    }
    const peer = pendingFilePeer;
    pendingFilePeer = null;
    if (!file || !peer) {
        return;
    }
    sendingTo[peer.id] = true;
    sendErrs[peer.id] = "";
    progress[peer.id] = "";
    try {
        const summary = await sendFile(peer, file);
        progress[peer.id] = describeOutcome(summary);
    } catch (e) {
        sendErrs[peer.id] = e.message || "Send failed";
    } finally {
        sendingTo[peer.id] = false;
    }
}

async function copyIncoming(item) {
    try {
        await navigator.clipboard.writeText(item.text);
    } catch {
        // Clipboard may be unavailable; nothing else to do.
    }
}

function downloadIncoming(item) {
    const url = URL.createObjectURL(
        new Blob([item.bytes], { type: item.mime }),
    );
    const a = document.createElement("a");
    a.href = url;
    a.download = item.name || "teleport-file";
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function onDeviceFrame(payload) {
    if (!payload) {
        return;
    }
    if (payload.type === "device.online") {
        if (peers.value.some((p) => p.id === payload.device_id)) {
            onlinePeerIds.value = new Set(onlinePeerIds.value).add(
                payload.device_id,
            );
        }
        if (typeof payload.queued === "number") {
            queuedCounts[payload.device_id] = payload.queued;
        }
        return;
    }
    if (payload.type === "device.offline") {
        const next = new Set(onlinePeerIds.value);
        next.delete(payload.device_id);
        onlinePeerIds.value = next;
        if (typeof payload.queued === "number") {
            queuedCounts[payload.device_id] = payload.queued;
        }
    }
    // device.msg frames are processed by the device channel's own bus
    // subscription (teleport.js) — teleport reassembly and pairing
    // confirmations work from any view; this modal only reads their results.
}

function onTeleportProgress({ peerId, sent, total, status }) {
    const noun = status === "queued" ? "Queued" : "Sent";
    progress[peerId] = `${noun} ${sent}/${total} chunks…`;
}

let offDevicePresence = null;

onMounted(async () => {
    offDevicePresence = onDevicePresence(onDeviceFrame);
    window.addEventListener("device:peers-changed", refreshPeers);
    // Subscribing drains the module-level inbox (teleport.js): items that
    // assembled while this modal was closed are delivered here, and new
    // completions are pushed as they arrive.
    setIncomingHandler((item) => {
        incomingItems.value.unshift({ ...item, receivedAt: Date.now() });
    });
    setProgressHandler(onTeleportProgress);
    refreshPeers();
    // Re-announce so presence converges immediately (the hello returns the
    // same-user registry to this connection — see the server presence sync).
    // Goes through sendDeviceHello so the announce carries the proof-of-
    // possession signature (M-5/M-6) — a bare device.hello is refused.
    try {
        await getOrCreateDevice();
        sendDeviceHello();
    } catch {
        // Device identity unavailable (no WebCrypto/IndexedDB); teleport
        // stays disabled.
    }
});

onUnmounted(() => {
    offDevicePresence?.();
    offDevicePresence = null;
    window.removeEventListener("device:peers-changed", refreshPeers);
    // Unsubscribing only detaches the handler: half-assembled transfers and
    // undelivered inbox items stay module-level in teleport.js so a reopened
    // modal resumes/drains them (M-9).
    setIncomingHandler(null);
    setProgressHandler(null);
});
</script>

<style scoped>
.modal-overlay {
    position: fixed;
    inset: 0;
    z-index: 2050;
    background: rgba(0, 0, 0, 0.6);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 1rem;
}

.teleport-modal {
    background: var(--panel-bg, #041019);
    border: 1px solid var(--border-color, #143c46);
    border-radius: 4px;
    width: 100%;
    max-width: 560px;
    max-height: min(80vh, 720px);
    display: flex;
    flex-direction: column;
    box-shadow: 0 8px 30px var(--shadow-color, rgba(0, 0, 0, 0.6));
}

.modal-header {
    display: flex;
    justify-content: space-between;
    align-items: center;
    padding: 16px 20px;
    border-bottom: 1px solid var(--border-color, #143c46);
}

.modal-header h2 {
    font-size: 1.1rem;
    margin: 0;
}

.modal-close-btn {
    font-size: 1.1rem;
    padding: 4px 8px;
}

.modal-body {
    padding: 16px 20px;
    overflow-y: auto;
}

.teleport-empty {
    margin: 0;
    font-size: 0.85rem;
    color: var(--font-color-secondary, #7aa695);
    line-height: 1.5;
}

/* Devices & Teleport */
.device-card {
    border: 1px solid var(--border-color);
    border-radius: 3px;
    padding: 0.75rem 0.9rem;
    margin-bottom: 0.9rem;
}

.device-card-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.6rem;
    margin-bottom: 0.5rem;
}

.device-card-title {
    font-size: 0.8rem;
    font-weight: 600;
    color: var(--font-color);
}

.device-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
    margin-top: 0.5rem;
}

.teleport-text {
    width: 100%;
    box-sizing: border-box;
    background: var(--raised-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
    color: var(--font-color);
    font-size: 0.8rem;
    padding: 0.4rem 0.5rem;
    resize: vertical;
}

.peer-row {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    padding: 0.35rem 0;
    border-bottom: 1px solid var(--border-color);
}

.peer-row:last-child {
    border-bottom: none;
}

.peer-status-dot {
    width: 9px;
    height: 9px;
    border-radius: 50%;
    flex-shrink: 0;
}

.peer-status-dot.peer-online {
    background: #22c55e;
    box-shadow: 0 0 4px #22c55e;
}

.peer-status-dot.peer-offline {
    background: #6b7280;
}

.peer-name {
    font-size: 0.8rem;
    color: var(--font-color);
    font-weight: 500;
    flex: 1;
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
}

.peer-fp {
    font-size: 0.7rem;
    color: var(--font-color-secondary);
    flex-shrink: 0;
}

.peer-queued-badge {
    font-size: 0.68rem;
    color: var(--accent-teal);
    border: 1px solid var(--border-color);
    border-radius: 2px;
    padding: 0.05rem 0.3rem;
    flex-shrink: 0;
}

.teleport-queue-hint {
    font-size: 0.68rem;
    color: var(--font-color-secondary);
    flex-shrink: 0;
    text-transform: uppercase;
    letter-spacing: 0.04em;
}

.peer-remove {
    flex-shrink: 0;
}

.teleport-peer {
    border: 1px solid var(--border-color);
    border-radius: 3px;
    padding: 0.6rem 0.7rem;
    margin-bottom: 0.6rem;
}

.teleport-peer-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.6rem;
    margin-bottom: 0.4rem;
}

.teleport-progress {
    font-size: 0.72rem;
    color: var(--accent-teal);
}

.hidden-file-input {
    display: none;
}

.incoming-item {
    border: 1px solid var(--border-color);
    border-radius: 3px;
    padding: 0.6rem 0.7rem;
    margin-bottom: 0.6rem;
}

.incoming-new {
    border-color: var(--accent-teal);
}

.incoming-head {
    display: flex;
    align-items: center;
    gap: 0.6rem;
}

.incoming-kind {
    font-size: 0.7rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--accent-teal);
    flex-shrink: 0;
}

.incoming-meta {
    font-size: 0.72rem;
    color: var(--font-color-secondary);
    flex-shrink: 0;
}

.incoming-text {
    background: var(--raised-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
    padding: 0.4rem 0.5rem;
    font-size: 0.78rem;
    color: var(--font-color);
    white-space: pre-wrap;
    word-break: break-word;
    max-height: 160px;
    overflow-y: auto;
    margin: 0.4rem 0 0;
}

.msg-error {
    color: var(--heading-color);
    font-size: 0.8rem;
    margin: 0;
}
</style>
