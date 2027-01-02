<template>
    <div class="record-audio">
        <div v-if="state === 'booting'" class="card">
            <div class="pulse">●</div>
            <p>Preparing microphone…</p>
        </div>

        <div v-else-if="state === 'invalid'" class="card">
            <h1>Recording</h1>
            <p>Invalid recorder link. Use <code>/recordaudio/&lt;parentId&gt;[/date]</code>.</p>
            <a class="btn" href="/">Back to notes</a>
        </div>

        <div v-else-if="state === 'needs-auth'" class="card">
            <h1>Sign in to MentisEterna</h1>
            <p>You need an active session to record audio.</p>
            <a class="btn" href="/">Sign in</a>
        </div>

        <div v-else-if="state === 'unconfigured'" class="card">
            <h1>Recording unavailable</h1>
            <p>Audio ingest is not configured on the server.</p>
            <a class="btn" href="/">Back to notes</a>
        </div>

        <div v-else-if="state === 'mic-denied'" class="card">
            <h1>Microphone needed</h1>
            <p>Recording needs microphone access. Grant it in the browser permission prompt, then try again.</p>
            <button class="btn" type="button" @click="requestMic">Try again</button>
        </div>

        <div v-else-if="state === 'recording'" class="card recording">
            <div class="rec-dot" aria-hidden="true"></div>
            <p class="elapsed">{{ elapsed }}</p>
            <div class="mic-level" :class="{ speaking }" role="status" aria-live="polite">
                <div class="level-track" aria-hidden="true">
                    <div class="level-fill" :style="{ width: levelPct + '%' }"></div>
                </div>
                <span class="level-label">{{ speaking ? "Speaking…" : "Mic ready" }}</span>
            </div>
            <label class="privacy-option">
                <input v-model="highPrivate" type="checkbox" />
                <span>High privacy for this note (no remote AI)</span>
            </label>
            <button class="btn stop" type="button" @click="stopRecording">Stop recording</button>
        </div>

        <div v-else-if="state === 'uploading'" class="card">
            <h1>Uploading…</h1>
            <p>Your recording is saved and being uploaded.</p>
            <div class="upload-progress" role="progressbar" aria-valuemin="0" aria-valuemax="100" :aria-valuenow="uploadPct">
                <div class="upload-fill" :style="{ width: uploadPct + '%' }"></div>
            </div>
            <p class="upload-pct">{{ uploadPct }}%</p>
        </div>

        <div v-else-if="state === 'done'" class="card">
            <h1>Note created</h1>
            <button class="btn" type="button" @click="openCreatedNote">{{ noteId ? "Open note" : "Back to notes" }}</button>
        </div>

        <div v-else-if="state === 'queued'" class="card">
            <h1>Recording saved</h1>
            <p>Could not upload right now. It will retry automatically when you are back online.</p>
            <button class="btn" type="button" @click="handleOnline">Try again</button>
        </div>

        <div v-else-if="state === 'save-failed'" class="card">
            <h1>Could not save</h1>
            <p>This browser could not store the recording locally.</p>
            <button class="btn" type="button" @click="retrySave">Try again</button>
        </div>
    </div>
</template>

<script setup>
import { ref, onMounted, onUnmounted } from "vue";
import { fetchSession } from "../api.js";
import {
    getIngestToken,
    consumeIngestTokenFromURL,
    addPendingAudio,
    removePendingAudio,
    listPendingAudio,
    uploadAudioRecording,
    flushPendingAudio,
} from "../audio/audioQueue.js";

const state = ref("booting");
const noteId = ref(null);
const elapsed = ref("00:00");
const levelPct = ref(0); // 0..100, bar fill width
const speaking = ref(false);
const uploadPct = ref(0); // 0..100, upload progress
const highPrivate = ref(false);

// URL parse, once: /recordaudio/<parentId>[/date]
const m = window.location.pathname.match(/^\/recordaudio\/(\d+)(?:\/(date))?\/?$/);
const parentId = m ? Number(m[1]) : NaN;
const dateFlag = m ? m[2] === "date" : false;
if (!m) {
    state.value = "invalid";
}

// Optional ?token=<ingest token> lets this page boot without a session
// (shared recorder link). Empty/absent -> session flow below.
// The token is read AND scrubbed from the address bar in one synchronous
// step at setup top level (before the first render): a permanent credential
// must not linger in history entries, proxy logs, or screenshots. Scrubbing
// is best-effort and never blocks the recorder boot.
const urlToken = consumeIngestTokenFromURL(window.location, history);

let recorder = null;
let stream = null;
let chunks = [];
let timerHandle = null;
let token = "";
let savedEntry = null;
let startTime = 0;
let booted = false;
let audioCtx = null;
let analyserNode = null;
let sourceNode = null;
let rafId = null;

const EXT_BY_MIME = {
    "audio/webm": "webm",
    "audio/ogg": "ogg",
    "audio/mp4": "m4a",
    "audio/mpeg": "mp3",
};

function pickRecorderMime() {
    if (typeof MediaRecorder === "undefined") {
        return "";
    }
    return (
        ["audio/webm;codecs=opus", "audio/webm", "audio/ogg;codecs=opus", "audio/mp4"].find((t) =>
            MediaRecorder.isTypeSupported(t),
        ) || ""
    );
}

function extFor(mimeType) {
    const base = String(mimeType || "").split(";")[0].trim();
    return EXT_BY_MIME[base] || "webm";
}

function pad2(n) {
    return String(n).padStart(2, "0");
}

function localTimestamp() {
    const d = new Date();
    return (
        `${d.getFullYear()}${pad2(d.getMonth() + 1)}${pad2(d.getDate())}` +
        `-${pad2(d.getHours())}${pad2(d.getMinutes())}${pad2(d.getSeconds())}`
    );
}

function updateElapsed() {
    const secs = Math.floor((Date.now() - startTime) / 1000);
    elapsed.value = `${pad2(Math.floor(secs / 60))}:${pad2(secs % 60)}`;
}

async function requestMic() {
    if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) {
        state.value = "mic-denied";
        return;
    }
    try {
        stream = await navigator.mediaDevices.getUserMedia({ audio: true });
        startRecorder(stream);
    } catch {
        state.value = "mic-denied";
    }
}

function setupLevelMeter(stream) {
    const AC = window.AudioContext || window.webkitAudioContext;
    if (!AC) return; // old browsers: no meter, recording unaffected
    audioCtx = new AC();
    sourceNode = audioCtx.createMediaStreamSource(stream);
    analyserNode = audioCtx.createAnalyser();
    analyserNode.fftSize = 1024;
    // Connect ONLY to the analyser — never to destination (no mic monitoring/echo).
    sourceNode.connect(analyserNode);
    audioCtx.resume().catch(() => {});
    const buf = new Uint8Array(analyserNode.fftSize);
    const tick = () => {
        if (!analyserNode) return;
        analyserNode.getByteTimeDomainData(buf);
        let sum = 0;
        for (let i = 0; i < buf.length; i++) {
            const v = (buf[i] - 128) / 128;
            sum += v * v;
        }
        const rms = Math.sqrt(sum / buf.length);
        const db = rms > 1e-4 ? 20 * Math.log10(rms) : -100;
        // -50 dB -> 0%, -10 dB -> 100%
        levelPct.value = Math.max(0, Math.min(100, Math.round(((db + 50) / 40) * 100)));
        // Hysteresis: enter "speaking" above -36 dB, leave below -42 dB (no flicker)
        if (!speaking.value && db > -36) speaking.value = true;
        else if (speaking.value && db < -42) speaking.value = false;
        rafId = requestAnimationFrame(tick);
    };
    rafId = requestAnimationFrame(tick);
}

function teardownLevelMeter() {
    if (rafId) {
        cancelAnimationFrame(rafId);
        rafId = null;
    }
    if (sourceNode) {
        try {
            sourceNode.disconnect();
        } catch { /* ignore */ }
        sourceNode = null;
    }
    if (audioCtx) {
        audioCtx.close().catch(() => {});
        audioCtx = null;
    }
    analyserNode = null;
    levelPct.value = 0;
    speaking.value = false;
}

function startRecorder(stream) {
    const mime = pickRecorderMime();
    recorder = new MediaRecorder(stream, mime ? { mimeType: mime } : undefined);
    chunks = [];
    recorder.ondataavailable = (e) => {
        if (e.data && e.data.size > 0) {
            chunks.push(e.data);
        }
    };
    recorder.onstop = onStop;
    recorder.start(1000); // 1s timeslice
    startTime = Date.now();
    timerHandle = setInterval(updateElapsed, 500);
    updateElapsed();
    state.value = "recording";
    setupLevelMeter(stream);
}

function stopRecording() {
    if (recorder && recorder.state !== "inactive") {
        recorder.stop();
    }
}

function onStop() {
    if (stream) {
        stream.getTracks().forEach((t) => t.stop());
    }
    teardownLevelMeter();
    if (timerHandle) {
        clearInterval(timerHandle);
        timerHandle = null;
    }
    const type = (recorder && recorder.mimeType) || "audio/webm";
    const blob = new Blob(chunks, { type });
    const entry = {
        id: (crypto.randomUUID && crypto.randomUUID()) || `rec-${Date.now()}-${Math.random().toString(36).slice(2)}`,
        parentId,
        dateFlag,
        highPrivate: highPrivate.value,
        blob,
        mimeType: type,
        filename: `recording-${localTimestamp()}.${extFor(type)}`,
        createdAt: Date.now(),
        attempts: 0,
    };
    persistAndUpload(entry);
}

async function persistAndUpload(entry) {
    savedEntry = entry;
    try {
        await addPendingAudio(entry);
    } catch {
        state.value = "save-failed";
        return;
    }
    await uploadEntry(entry);
}

async function uploadEntry(entry) {
    state.value = "uploading";
    uploadPct.value = 0;
    try {
        const res = await uploadAudioRecording(
            token,
            entry.parentId,
            entry.dateFlag,
            entry.blob,
            entry.filename,
            (pct) => {
                uploadPct.value = pct;
            },
            entry.highPrivate,
        );
        await removePendingAudio(entry.id);
        noteId.value = res && res.note && res.note.id ? res.note.id : null;
        state.value = "done";
    } catch {
        state.value = "queued";
    }
}

function openCreatedNote() {
    window.location.href = noteId.value ? `/note/${noteId.value}` : "/";
}

async function retrySave() {
    if (!savedEntry) {
        return;
    }
    try {
        await addPendingAudio(savedEntry);
    } catch {
        state.value = "save-failed";
        return;
    }
    await uploadEntry(savedEntry);
}

async function handleOnline() {
    if (!token) {
        return;
    }
    try {
        await flushPendingAudio(token);
    } catch {
        // flush never throws; belt and suspenders.
    }
    if (state.value === "queued" && savedEntry) {
        let pending;
        try {
            pending = await listPendingAudio();
        } catch {
            pending = [];
        }
        if (!pending.some((p) => p.id === savedEntry.id)) {
            noteId.value = null;
            state.value = "done";
        }
    }
}

async function boot() {
    if (booted || state.value === "invalid") {
        return;
    }
    booted = true;
    if (urlToken) {
        token = urlToken;
    } else {
        try {
            await fetchSession();
        } catch {
            state.value = "needs-auth";
            return;
        }
        try {
            token = await getIngestToken();
        } catch (e) {
            state.value = e && e.status === 401 ? "needs-auth" : "unconfigured";
            return;
        }
    }
    // Retry recordings left pending by earlier sessions.
    flushPendingAudio(token).catch(() => {});
    await requestMic();
}

onMounted(() => {
    window.addEventListener("online", handleOnline);
    boot();
});

onUnmounted(() => {
    window.removeEventListener("online", handleOnline);
    teardownLevelMeter();
    if (timerHandle) {
        clearInterval(timerHandle);
        timerHandle = null;
    }
    if (recorder && recorder.state !== "inactive") {
        try {
            recorder.stop();
        } catch {
            // no-op: stopping may fail without data
        }
    }
    if (stream) {
        stream.getTracks().forEach((t) => t.stop());
    }
});
</script>

<style scoped>
.record-audio {
    min-height: 100vh;
    display: flex;
    align-items: center;
    justify-content: center;
    background: #01070c;
    color: var(--font-color, #cbe8dc);
    font-family: var(--font-mono, ui-monospace, monospace);
    padding: 24px;
    box-sizing: border-box;
}

.card {
    text-align: center;
    max-width: 420px;
    width: 100%;
    padding: 32px 24px;
    border-radius: 4px;
    background: var(--panel-bg, #041019);
    border: 1px solid var(--border-color, #143c46);
    box-sizing: border-box;
}

.card h1 {
    margin: 0 0 12px;
    font-size: 20px;
}

.card p {
    margin: 0 0 20px;
    line-height: 1.5;
    color: var(--font-color-secondary, #7aa695);
}

.card code {
    background: var(--panel-bg, #041019);
    padding: 2px 6px;
    border-radius: 4px;
    color: var(--accent-teal, #3fe0cf);
}

.privacy-option {
    display: flex;
    align-items: center;
    justify-content: center;
    gap: 8px;
    margin: 0 0 20px;
    color: var(--font-color-secondary, #7aa695);
    font-size: 13px;
    cursor: pointer;
}

.privacy-option input {
    width: 18px;
    height: 18px;
    accent-color: var(--accent-teal, #3fe0cf);
}

.btn {
    display: inline-block;
    padding: 10px 22px;
    border: none;
    border-radius: 3px;
    background: var(--accent-teal, #3fe0cf);
    color: var(--html-bg, #01070c);
    font-size: 15px;
    font-weight: 700;
    cursor: pointer;
    text-decoration: none;
}

.btn:hover {
    background: #5fe9da;
}

.btn.stop {
    background: var(--heading-color);
}

.btn.stop:hover {
    background: #ff744d;
}

.pulse {
    color: var(--heading-color);
    font-size: 28px;
    animation: pulse 1.2s ease-in-out infinite;
}

@keyframes pulse {
    0%,
    100% {
        opacity: 1;
    }
    50% {
        opacity: 0.25;
    }
}

.rec-dot {
    width: 18px;
    height: 18px;
    border-radius: 50%;
    background: var(--heading-color);
    margin: 0 auto 16px;
    animation: pulse 1.2s ease-in-out infinite;
}

.elapsed {
    font-size: 44px;
    font-weight: 700;
    font-variant-numeric: tabular-nums;
    margin: 0 0 24px;
    color: var(--font-color);
}

.card a:not(.btn) {
    color: var(--accent-teal);
}

.mic-level {
    max-width: 260px;
    margin: 0 auto 20px;
}
.level-track {
    height: 8px;
    border-radius: 4px;
    background: var(--border-color);
    overflow: hidden;
}
.level-fill {
    height: 100%;
    border-radius: 4px;
    background: var(--accent-teal);
    transition: width 60ms linear;
}
.mic-level.speaking .level-fill {
    background: #22c55e;
}
.level-label {
    display: block;
    margin-top: 8px;
    font-size: 13px;
    color: var(--font-color-secondary);
}
.mic-level.speaking .level-label {
    color: #22c55e;
    font-weight: 600;
}

.upload-progress {
    max-width: 260px;
    margin: 0 auto 8px;
    height: 8px;
    border-radius: 4px;
    background: var(--border-color);
    overflow: hidden;
}
.upload-fill {
    height: 100%;
    border-radius: 4px;
    background: var(--accent-teal);
    transition: width 120ms linear;
}
.upload-pct {
    font-size: 13px;
}
</style>
