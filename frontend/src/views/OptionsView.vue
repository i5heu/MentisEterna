<template>
    <div class="options-wrap">
        <div class="options-card">
            <div class="options-header">
                    <div class="options-header-top">
                        <h1
                            class="options-title shortcut-anchor"
                            :title="getShortcutLabel('show-shortcuts')"
                        >
                            Options
                            <ShortcutHint
                                v-if="shortcutHintsVisible"
                                :label="getHintLabel('show-shortcuts')"
                            />
                        </h1>
                        <span class="ws-indicator" :class="{ connected: wsConnected, disconnected: !wsConnected }" :title="wsIndicatorTitle">
                            <span class="ws-dot"></span>
                            <span v-if="wsLatency != null" class="ws-latency">{{ wsLatency }} ms</span>
                        </span>
                    </div>
                    <button
                        class="btn-ghost back-btn shortcut-anchor"
                        :title="getShortcutLabel('back-to-notes')"
                        @click="goBack"
                    >
                        ← Back to Notes
                        <ShortcutHint
                            v-if="shortcutHintsVisible"
                            :label="getHintLabel('back-to-notes')"
                        />
                    </button>
            </div>

            <!-- Section: Server Stats -->
            <section class="options-section">
                <h2 class="section-title">Server Stats</h2>
                <p class="section-desc">
                    Overview of database size, embeddings, media usage, and
                    backup storage.
                </p>
                <button
                    class="btn-ghost"
                    :disabled="serverStatsAction.busy"
                    @click="fetchStats"
                >
                    {{ serverStatsAction.busy ? "Loading…" : "Refresh Stats" }}
                </button>
                <div v-if="serverStats" class="status-block">
                    <div class="status-row">
                        <span class="status-label">Total Notes</span>
                        <code class="status-value">{{
                            serverStats.total_notes >= 0
                                ? serverStats.total_notes.toLocaleString()
                                : "N/A"
                        }}</code>
                    </div>
                    <!-- Embeddings -->
                    <div class="status-row">
                        <span class="status-label">Note Embeddings</span>
                        <code class="status-value">{{
                            serverStats.vss_notes_count >= 0
                                ? serverStats.vss_notes_count
                                : "N/A"
                        }}</code>
                    </div>
                    <div class="status-row">
                        <span class="status-label">OCR Embeddings</span>
                        <code class="status-value">{{
                            serverStats.vss_ocr_count >= 0
                                ? serverStats.vss_ocr_count
                                : "N/A"
                        }}</code>
                    </div>
                    <div class="status-row">
                        <span class="status-label">STT Embeddings</span>
                        <code class="status-value">{{
                            serverStats.vss_stt_count >= 0
                                ? serverStats.vss_stt_count
                                : "N/A"
                        }}</code>
                    </div>
                    <!-- Sizes -->
                    <div class="status-row">
                        <span class="status-label">DB Size</span>
                        <code class="status-value">{{
                            formatBytes(serverStats.db_size_bytes)
                        }}</code>
                    </div>
                    <div class="status-row">
                        <span class="status-label">Media Usage</span>
                        <code class="status-value">{{
                            formatBytes(serverStats.media_size_bytes)
                        }}</code>
                    </div>
                    <!-- Backups -->
                    <div class="status-row">
                        <span class="status-label">Backup Count</span>
                        <code class="status-value">{{
                            serverStats.backup_count >= 0
                                ? serverStats.backup_count
                                : "N/A"
                        }}</code>
                    </div>
                    <div class="status-row">
                        <span class="status-label">Backup Size</span>
                        <code class="status-value">{{
                            formatBytes(serverStats.backup_size_bytes)
                        }}</code>
                    </div>
                    <div class="status-row stats-total">
                        <span class="status-label">Total Size</span>
                        <code class="status-value">{{
                            formatBytes(
                                (serverStats.db_size_bytes >= 0 ? serverStats.db_size_bytes : 0) +
                                (serverStats.media_size_bytes >= 0 ? serverStats.media_size_bytes : 0) +
                                (serverStats.backup_size_bytes >= 0 ? serverStats.backup_size_bytes : 0),
                            )
                        }}</code>
                    </div>
                    <div
                        v-if="serverStats.backup_error"
                        class="status-row"
                    >
                        <span class="status-label">Backup Error</span>
                        <span class="status-msg status-err-msg">{{
                            serverStats.backup_error
                        }}</span>
                    </div>
                </div>
                <p v-if="serverStatsAction.err" class="msg-error">
                    {{ serverStatsAction.err }}
                </p>
            </section>

            <!-- Section: Job Queue -->
            <section class="options-section">
                <h2 class="section-title">Job Queue</h2>
                <p class="section-desc">
                    View and manage background jobs (embeddings, OCR, STT,
                    backups). Running jobs report live progress; wedged
                    jobs are timed out and re-queued automatically.
                </p>

                <!-- Job system stats -->
                <div v-if="jobStats" class="job-stats">
                    <div class="job-stats-chips">
                        <span class="stat-chip">
                            Workers
                            {{ jobStats.workers.busy }}/{{
                                jobStats.workers.total
                            }}
                            busy
                        </span>
                        <span class="stat-chip">
                            Fast lane
                            {{ jobStats.workers.fast_busy }}/{{
                                jobStats.workers.fast_total
                            }}
                        </span>
                        <span class="stat-chip">
                            Queue {{ jobStats.queue.planned }}
                        </span>
                        <span class="stat-chip">
                            Running {{ jobStats.queue.running }}
                        </span>
                        <span class="stat-chip" v-if="jobStats.queue.delayed">
                            Backoff {{ jobStats.queue.delayed }}
                        </span>
                        <span class="stat-chip">
                            24h ✓{{ jobStats.last_24h.done }} ✗{{
                                jobStats.last_24h.errored
                            }}
                        </span>
                    </div>
                    <div v-if="jobStats.definitions.length" class="job-defs-wrap">
                        <table class="job-defs">
                            <thead>
                                <tr>
                                    <th>Job</th>
                                    <th>Schedule</th>
                                    <th>Runs</th>
                                    <th>Success</th>
                                    <th>Avg</th>
                                    <th>Last</th>
                                    <th class="num">⏵/⏳</th>
                                </tr>
                            </thead>
                            <tbody>
                                <tr
                                    v-for="d in jobStats.definitions"
                                    :key="d.id"
                                >
                                    <td class="job-def-name">
                                        <span class="job-def-id">{{ d.plugin_id }}</span>
                                        {{ d.job_name }}
                                        <span v-if="d.priority > 0" title="High priority">⚡</span>
                                    </td>
                                    <td class="job-def-sched">{{
                                        d.schedule || "on demand"
                                    }}</td>
                                    <td class="num">{{ d.runs_total }}</td>
                                    <td class="num">{{
                                        fmtSuccess(d)
                                    }}</td>
                                    <td class="num">{{
                                        fmtMs(d.avg_duration_ms)
                                    }}</td>
                                    <td
                                        class="job-def-last"
                                        :class="'last-' + (d.last_status || '')"
                                    >
                                        {{ fmtLast(d) }}
                                    </td>
                                    <td class="num">
                                        {{ d.running }}/{{ d.queued }}
                                    </td>
                                </tr>
                            </tbody>
                        </table>
                    </div>
                </div>

                <div class="job-queue-embed">
                    <JobQueue
                        :token="token"
                        :inline="true"
                        @job-done="() => {}"
                    />
                </div>
            </section>

            <!-- Section: Devices & Teleport -->
            <section class="options-section">
                <h2 class="section-title">Devices &amp; Teleport</h2>
                <p class="section-desc">
                    Pair this browser with your other devices. The other device
                    confirms each pairing — after that both devices are
                    connected both ways. Send text or files by clicking the app
                    title. Payloads are encrypted end to end — the server only
                    relays opaque ciphertext.
                </p>

                <!-- My device -->
                <div class="device-card">
                    <div class="device-card-header">
                        <span class="device-card-title">This device</span>
                        <input
                            v-model="myName"
                            class="device-name-input"
                            placeholder="Name this device"
                            @change="saveMyName"
                        />
                    </div>
                    <div class="status-row">
                        <span class="status-label">Fingerprint</span>
                        <code class="status-value device-fp">{{
                            shortFingerprint(myDeviceId)
                        }}</code>
                    </div>
                    <div class="device-actions">
                        <button
                            class="btn-ghost"
                            :disabled="myDeviceId === ''"
                            @click="toggleQR"
                        >
                            {{ showQR ? "Hide QR" : "Show QR" }}
                        </button>
                        <button
                            class="btn-ghost"
                            :disabled="myDeviceId === ''"
                            @click="copyShareCode"
                        >
                            Copy code
                        </button>
                    </div>
                    <img
                        v-if="showQR && qrDataUrl"
                        :src="qrDataUrl"
                        alt="Pairing QR code"
                        class="device-qr"
                    />
                    <p v-if="myDeviceMsg" class="msg-ok">{{ myDeviceMsg }}</p>
                </div>

                <!-- Pair a device -->
                <div class="device-card">
                    <div class="device-card-header">
                        <span class="device-card-title">Pair a device</span>
                    </div>
                    <textarea
                        v-model="pairCode"
                        class="pair-code-input"
                        rows="3"
                        placeholder='Paste the other device pairing code here (from its "Copy code" button or QR).'
                    ></textarea>
                    <div class="device-actions">
                        <button
                            class="btn-ghost"
                            :disabled="pairing || pairingPending || !pairCode.trim()"
                            @click="pairWithCode"
                        >
                            {{ pairing ? "Pairing…" : "Pair with code" }}
                        </button>
                        <button
                            class="btn-ghost"
                            :disabled="scanning || pairingPending"
                            @click="scanQR"
                        >
                            {{ scanning ? "Scanning…" : "Scan QR" }}
                        </button>
                    </div>
                    <canvas
                        ref="scanCanvas"
                        class="scan-canvas"
                        style="display: none"
                    ></canvas>
                    <!-- Camera preview: MUST be visible while scanning — a
                         display:none video shows the user nothing (and on
                         iOS Safari it does not even play). muted + playsinline
                         are required for camera streams to start on mobile. -->
                    <video
                        v-show="scanning"
                        ref="scanVideo"
                        class="scan-video"
                        muted
                        playsinline
                        autoplay
                    ></video>
                    <p v-if="scanning" class="msg-info scan-hint">
                        Point the camera at the other device's pairing QR code…
                    </p>
                    <p v-if="pairingState?.state === 'pending'" class="msg-info">
                        Waiting for {{ pairingState.targetName }} to confirm the
                        connection…
                        <button
                            class="btn-ghost btn-sm"
                            @click="cancelPairing"
                        >
                            Cancel
                        </button>
                    </p>
                    <p v-else-if="pairingState?.state === 'accepted'" class="msg-ok">
                        Connected to {{ pairingState.targetName }} — both devices
                        can now exchange data.
                    </p>
                    <p v-else-if="pairingState?.state === 'declined'" class="msg-error">
                        {{ pairingState.targetName }} declined the connection
                        request.
                    </p>
                    <p v-else-if="pairingState?.state === 'error'" class="msg-error">
                        {{ pairingState.error }}
                    </p>
                    <p v-if="pairOk" class="msg-ok">{{ pairOk }}</p>
                    <p v-if="pairErr" class="msg-error">{{ pairErr }}</p>
                </div>

            </section>

            <!-- Section: Printer Connection -->
            <section class="options-section">
                <h2 class="section-title">Printer Connection</h2>
                <p class="section-desc">
                    Thermal receipt printer used for printing recipes and other
                    notes.
                </p>
                <button
                    class="btn-ghost shortcut-anchor"
                    :title="getShortcutLabel('check-printer')"
                    :disabled="printerAction.busy"
                    @click="checkPrinter"
                >
                    {{ printerAction.busy ? "Checking…" : "Check Connection" }}
                    <ShortcutHint
                        v-if="
                            shortcutHintsVisible &&
                            isShortcutEnabled('check-printer')
                        "
                        :label="getHintLabel('check-printer')"
                    />
                </button>
                <div v-if="printerStatus" class="status-block">
                    <div class="status-row">
                        <span class="status-label">Status</span>
                        <span
                            class="status-badge"
                            :class="
                                printerStatus.connected
                                    ? 'status-ok'
                                    : 'status-err'
                            "
                        >
                            {{
                                printerStatus.connected
                                    ? "Connected"
                                    : "Not Connected"
                            }}
                        </span>
                    </div>
                    <div v-if="printerStatus.connected" class="status-row">
                        <span class="status-label">Details</span>
                        <span class="status-value">{{
                            printerStatus.method ||
                            printerStatus.device_path ||
                            "Detected"
                        }}</span>
                    </div>
                    <div v-if="printerStatus.error" class="status-row">
                        <span class="status-label">Error</span>
                        <span class="status-msg status-err-msg">{{
                            printerStatus.error
                        }}</span>
                    </div>
                    <div
                        v-if="
                            printerStatus.checked &&
                            printerStatus.checked.length
                        "
                        class="status-row"
                    >
                        <span class="status-label">Checked</span>
                        <span class="status-value">{{
                            printerStatus.checked.join(", ")
                        }}</span>
                    </div>
                </div>
                <p v-if="printerAction.err" class="msg-error">{{ printerAction.err }}</p>
            </section>

            <!-- Section: AI API Connection -->
            <section class="options-section">
                <h2 class="section-title">AI API Connection</h2>
                <p class="section-desc">
                    LocalAI instance providing embeddings, title generation,
                    OCR, and speech-to-text. Models and tiers are configurable
                    in config.toml under [llm].
                </p>
                <button
                    class="btn-ghost shortcut-anchor"
                    :title="getShortcutLabel('check-ai')"
                    :disabled="aiAction.busy"
                    @click="checkAI"
                >
                    {{ aiAction.busy ? "Testing…" : "Test Connection" }}
                    <ShortcutHint
                        v-if="
                            shortcutHintsVisible &&
                            isShortcutEnabled('check-ai')
                        "
                        :label="getHintLabel('check-ai')"
                    />
                </button>
                <div v-if="aiStatus" class="status-block">
                    <div class="status-row">
                        <span class="status-label">Base URL</span>
                        <code class="status-value">{{
                            aiStatus.base_url
                        }}</code>
                    </div>
                    <!-- VSS (Vector Search) -->
                    <div class="status-row">
                        <span class="status-label">VSS (Vector Search)</span>
                        <span
                            class="status-badge"
                            :class="
                                aiStatus.vss && aiStatus.vss.available
                                    ? 'status-ok'
                                    : 'status-err'
                            "
                        >
                            {{
                                aiStatus.vss && aiStatus.vss.available
                                    ? "Available"
                                    : "Unavailable"
                            }}
                        </span>
                    </div>
                    <div
                        v-if="
                            aiStatus.vss &&
                            aiStatus.vss.available &&
                            aiStatus.vss.notes_count !== undefined &&
                            aiStatus.vss.notes_count >= 0
                        "
                        class="status-row"
                    >
                        <span class="status-label">Note Embeddings</span>
                        <code class="status-value">{{
                            aiStatus.vss.notes_count
                        }}</code>
                    </div>
                    <div
                        v-if="
                            aiStatus.vss &&
                            aiStatus.vss.available &&
                            aiStatus.vss.ocr_files_count !== undefined &&
                            aiStatus.vss.ocr_files_count >= 0
                        "
                        class="status-row"
                    >
                        <span class="status-label">OCR Embeddings</span>
                        <code class="status-value">{{
                            aiStatus.vss.ocr_files_count
                        }}</code>
                    </div>
                    <div
                        v-if="
                            aiStatus.vss &&
                            aiStatus.vss.available &&
                            aiStatus.vss.stt_files_count !== undefined &&
                            aiStatus.vss.stt_files_count >= 0
                        "
                        class="status-row"
                    >
                        <span class="status-label">STT Embeddings</span>
                        <code class="status-value">{{
                            aiStatus.vss.stt_files_count
                        }}</code>
                    </div>
                    <div
                        v-if="aiStatus.vss && aiStatus.vss.error"
                        class="status-row"
                    >
                        <span class="status-label">VSS Error</span>
                        <span class="status-msg status-err-msg">{{
                            aiStatus.vss.error
                        }}</span>
                    </div>
                    <!-- Per-service status -->
                    <div
                        v-for="svc in ['embedding', 'chat', 'ocr', 'stt']"
                        :key="svc"
                        class="status-row"
                    >
                        <span class="status-label">{{
                            svc.charAt(0).toUpperCase() + svc.slice(1)
                        }}</span>
                        <span
                            class="status-badge"
                            :class="
                                aiStatus[svc].ok ? 'status-ok' : 'status-err'
                            "
                        >
                            {{ aiStatus[svc].ok ? "OK" : "Error" }}
                        </span>
                    </div>
                    <div
                        v-for="svc in ['embedding', 'chat', 'ocr', 'stt']"
                        :key="'model-' + svc"
                        class="status-row"
                    >
                        <span class="status-label">{{
                            svc.charAt(0).toUpperCase() +
                            svc.slice(1) +
                            " Model"
                        }}</span>
                        <code class="status-value">{{
                            aiStatus[svc].model
                        }}</code>
                    </div>
                    <div
                        v-for="svc in ['embedding', 'chat', 'ocr', 'stt']"
                        :key="'err-' + svc"
                    >
                        <div v-if="aiStatus[svc].error" class="status-row">
                            <span class="status-label">{{
                                svc.charAt(0).toUpperCase() +
                                svc.slice(1) +
                                " Error"
                            }}</span>
                            <span class="status-msg status-err-msg">{{
                                aiStatus[svc].error
                            }}</span>
                        </div>
                    </div>
                    <!-- Tiers -->
                    <template v-if="aiStatus.tiers">
                        <div
                            v-for="t in Object.keys(aiStatus.tiers)"
                            :key="'tier-model-' + t"
                            class="status-row"
                        >
                            <span class="status-label">{{
                                t.charAt(0).toUpperCase() +
                                t.slice(1) +
                                " Model"
                            }}</span>
                            <code class="status-value">{{
                                aiStatus.tiers[t].model || "—"
                            }}</code>
                        </div>
                        <div
                            v-for="t in Object.keys(aiStatus.tiers)"
                            :key="'tier-url-' + t"
                            class="status-row"
                        >
                            <span class="status-label">{{
                                t.charAt(0).toUpperCase() +
                                t.slice(1) +
                                " Base URL"
                            }}</span>
                            <code class="status-value">{{
                                aiStatus.tiers[t].base_url || "—"
                            }}</code>
                        </div>
                    </template>
                    <!-- Feature bindings -->
                    <template v-if="aiStatus.features">
                        <div
                            v-for="f in [
                                'title',
                                'tags',
                                'subtasks',
                                'ocr',
                                'stt',
                            ]"
                            :key="'feat-model-' + f"
                            class="status-row"
                        >
                            <span class="status-label">{{
                                f.charAt(0).toUpperCase() +
                                f.slice(1) +
                                " (tier: " +
                                aiStatus.features[f].tier +
                                ")"
                            }}</span>
                            <code class="status-value">{{
                                aiStatus.features[f].model
                            }}</code>
                        </div>
                        <div
                            v-for="f in [
                                'title',
                                'tags',
                                'subtasks',
                                'ocr',
                                'stt',
                            ]"
                            :key="'feat-url-' + f"
                            class="status-row"
                        >
                            <span class="status-label">{{
                                f.charAt(0).toUpperCase() +
                                f.slice(1) +
                                " Base URL"
                            }}</span>
                            <code class="status-value">{{
                                aiStatus.features[f].base_url
                            }}</code>
                        </div>
                    </template>
                </div>
                <p v-if="aiAction.err" class="msg-error">{{ aiAction.err }}</p>
            </section>

            <!-- Section: Backup -->
            <section class="options-section">
                <h2 class="section-title">Database Backup</h2>
                <p class="section-desc">
                    Create an AES-256-GCM encrypted backup and upload it to all
                    configured S3 endpoints.
                </p>
                <button
                    class="btn-amber shortcut-anchor"
                    :title="getShortcutLabel('trigger-backup')"
                    :disabled="backupAction.busy"
                    @click="triggerBackup"
                >
                    {{ backupAction.busy ? "Enqueuing…" : "Create Backup Now" }}
                    <ShortcutHint
                        v-if="
                            shortcutHintsVisible &&
                            isShortcutEnabled('trigger-backup')
                        "
                        :label="getHintLabel('trigger-backup')"
                    />
                </button>
                <p v-if="backupAction.err" class="msg-error">{{ backupAction.err }}</p>
                <p v-if="backupAction.ok" class="msg-ok">{{ backupAction.ok }}</p>
            </section>

            <!-- Section: Authentication -->
            <section class="options-section">
                <h2 class="section-title">Authentication</h2>
                <p class="section-desc">
                    Register a passkey to sign in without a password. Passkeys
                    are device-bound and more secure than passwords alone.
                </p>
                <button
                    class="btn-ghost shortcut-anchor"
                    :title="getShortcutLabel('register-passkey')"
                    :disabled="passkeyAction.busy"
                    @click="registerPasskey"
                >
                    &#128273;
                    {{
                        passkeyAction.busy ? "Registering…" : "Register Passkey"
                    }}
                    <ShortcutHint
                        v-if="
                            shortcutHintsVisible &&
                            isShortcutEnabled('register-passkey')
                        "
                        :label="getHintLabel('register-passkey')"
                    />
                </button>
                <p v-if="passkeyAction.err" class="msg-error">
                    {{ passkeyAction.err }}
                </p>
                <p v-if="regPasskeyOk" class="msg-ok">Passkey registered.</p>
            </section>

            <!-- Section: Reindex & Maintenance -->
            <section class="options-section">
                <h2 class="section-title">Re-Index &amp; Maintenance</h2>
                <p class="section-desc">
                    Re-index notes or file contents whose vector embeddings are
                    missing. Use these if search isn't finding recent notes, or
                    after a model/embedding dimension change.
                </p>

                <div class="reindex-grid">
                    <!-- Reindex Notes -->
                    <div class="reindex-card">
                        <div class="reindex-card-top">
                            <div class="reindex-card-header">
                                <span class="reindex-icon">📝</span>
                                <div>
                                    <h3>Re-Index Notes</h3>
                                    <p class="reindex-card-desc">
                                        Re-generate vector embeddings for all
                                        notes missing them.
                                    </p>
                                </div>
                            </div>
                            <button
                                class="btn-amber btn-sm shortcut-anchor"
                                :title="getShortcutLabel('reindex-notes')"
                                :disabled="reindexNotesAction.busy"
                                @click="reindexNotes"
                            >
                                {{
                                    reindexNotesAction.busy
                                        ? "Enqueuing…"
                                        : "Re-Index All Notes"
                                }}
                                <ShortcutHint
                                    v-if="
                                        shortcutHintsVisible &&
                                        isShortcutEnabled('reindex-notes')
                                    "
                                    :label="getHintLabel('reindex-notes')"
                                />
                            </button>
                        </div>
                        <div
                            v-if="reindexNotesAction.err || reindexNotesAction.ok"
                            class="reindex-card-status"
                        >
                            <p v-if="reindexNotesAction.err" class="msg-error">
                                {{ reindexNotesAction.err }}
                            </p>
                            <p v-if="reindexNotesAction.ok" class="msg-ok">
                                {{ reindexNotesAction.ok }}
                            </p>
                        </div>
                    </div>

                    <!-- Reindex OCR -->
                    <div class="reindex-card">
                        <div class="reindex-card-top">
                            <div class="reindex-card-header">
                                <span class="reindex-icon">🖼</span>
                                <div>
                                    <h3>Re-Index OCR</h3>
                                    <p class="reindex-card-desc">
                                        Re-generate embeddings for OCR-scanned
                                        file contents.
                                    </p>
                                </div>
                            </div>
                            <div class="reindex-card-actions">
                                <button
                                    class="btn-amber btn-sm shortcut-anchor"
                                    :title="getShortcutLabel('reindex-ocr')"
                                    :disabled="reindexOCRAction.busy || reindexAllOCRAction.busy"
                                    @click="reindexOCR"
                                >
                                    {{
                                        reindexOCRAction.busy
                                            ? "Enqueuing…"
                                            : "Re-Index Missing"
                                    }}
                                    <ShortcutHint
                                        v-if="
                                            shortcutHintsVisible &&
                                            isShortcutEnabled('reindex-ocr')
                                        "
                                        :label="getHintLabel('reindex-ocr')"
                                    />
                                </button>
                                <button
                                    class="btn-danger btn-sm"
                                    :disabled="reindexOCRAction.busy || reindexAllOCRAction.busy"
                                    @click="reindexAllOCR"
                                >
                                    {{
                                        reindexAllOCRAction.busy
                                            ? "Enqueuing…"
                                            : "Re-Index All"
                                    }}
                                </button>
                            </div>
                        </div>
                        <div
                            v-if="reindexOCRAction.err || reindexOCRAction.ok"
                            class="reindex-card-status"
                        >
                            <p v-if="reindexOCRAction.err" class="msg-error">
                                {{ reindexOCRAction.err }}
                            </p>
                            <p v-if="reindexOCRAction.ok" class="msg-ok">
                                {{ reindexOCRAction.ok }}
                            </p>
                        </div>
                        <div
                            v-if="reindexAllOCRAction.err || reindexAllOCRAction.ok"
                            class="reindex-card-status"
                        >
                            <p v-if="reindexAllOCRAction.err" class="msg-error">
                                {{ reindexAllOCRAction.err }}
                            </p>
                            <p v-if="reindexAllOCRAction.ok" class="msg-ok">
                                {{ reindexAllOCRAction.ok }}
                            </p>
                        </div>
                    </div>

                    <!-- Reindex STT -->
                    <div class="reindex-card">
                        <div class="reindex-card-top">
                            <div class="reindex-card-header">
                                <span class="reindex-icon">🎤</span>
                                <div>
                                    <h3>Re-Index STT</h3>
                                    <p class="reindex-card-desc">
                                        Re-generate embeddings for
                                        speech-to-text transcriptions.
                                    </p>
                                </div>
                            </div>
                            <div class="reindex-card-actions">
                                <button
                                    class="btn-amber btn-sm shortcut-anchor"
                                    :title="getShortcutLabel('reindex-stt')"
                                    :disabled="reindexSTTAction.busy || reindexAllSTTAction.busy"
                                    @click="reindexSTT"
                                >
                                    {{
                                        reindexSTTAction.busy
                                            ? "Enqueuing…"
                                            : "Re-Index Missing"
                                    }}
                                    <ShortcutHint
                                        v-if="
                                            shortcutHintsVisible &&
                                            isShortcutEnabled('reindex-stt')
                                        "
                                        :label="getHintLabel('reindex-stt')"
                                    />
                                </button>
                                <button
                                    class="btn-danger btn-sm"
                                    :disabled="reindexSTTAction.busy || reindexAllSTTAction.busy"
                                    @click="reindexAllSTT"
                                >
                                    {{
                                        reindexAllSTTAction.busy
                                            ? "Enqueuing…"
                                            : "Re-Index All"
                                    }}
                                </button>
                            </div>
                        </div>
                        <div
                            v-if="reindexSTTAction.err || reindexSTTAction.ok"
                            class="reindex-card-status"
                        >
                            <p v-if="reindexSTTAction.err" class="msg-error">
                                {{ reindexSTTAction.err }}
                            </p>
                            <p v-if="reindexSTTAction.ok" class="msg-ok">
                                {{ reindexSTTAction.ok }}
                            </p>
                        </div>
                        <div
                            v-if="reindexAllSTTAction.err || reindexAllSTTAction.ok"
                            class="reindex-card-status"
                        >
                            <p v-if="reindexAllSTTAction.err" class="msg-error">
                                {{ reindexAllSTTAction.err }}
                            </p>
                            <p v-if="reindexAllSTTAction.ok" class="msg-ok">
                                {{ reindexAllSTTAction.ok }}
                            </p>
                        </div>
                    </div>

                    <!-- Refresh All Auto Tags -->
                    <div class="reindex-card">
                        <div class="reindex-card-top">
                            <div class="reindex-card-header">
                                <span class="reindex-icon">🏷</span>
                                <div>
                                    <h3>Refresh All Auto Tags</h3>
                                    <p class="reindex-card-desc">
                                        Re-run the chat model across all notes to
                                        rebuild generated auto tags from the
                                        latest content and current tag catalog.
                                    </p>
                                </div>
                            </div>
                            <button
                                class="btn-amber btn-sm shortcut-anchor"
                                :title="getShortcutLabel('refresh-auto-tags')"
                                :disabled="autoTagsAction.busy"
                                @click="refreshAllAutoTags"
                            >
                                {{
                                    autoTagsAction.busy
                                        ? "Enqueuing…"
                                        : "Refresh All Auto Tags"
                                }}
                                <ShortcutHint
                                    v-if="
                                        shortcutHintsVisible &&
                                        isShortcutEnabled('refresh-auto-tags')
                                    "
                                    :label="getHintLabel('refresh-auto-tags')"
                                />
                            </button>
                        </div>
                        <div
                            v-if="
                                autoTagsAction.err ||
                                autoTagsAction.ok
                            "
                            class="reindex-card-status"
                        >
                            <p v-if="autoTagsAction.err" class="msg-error">
                                {{ autoTagsAction.err }}
                            </p>
                            <p v-if="autoTagsAction.ok" class="msg-ok">
                                {{ autoTagsAction.ok }}
                            </p>
                        </div>
                    </div>

                    <!-- Recalculate Ingredient Categories -->
                    <div class="reindex-card">
                        <div class="reindex-card-top">
                            <div class="reindex-card-header">
                                <span class="reindex-icon">🛒</span>
                                <div>
                                    <h3>Recalculate Ingredient Categories</h3>
                                    <p class="reindex-card-desc">
                                        Re-run embedding matching for all recipe
                                        ingredients and refresh their stored
                                        grocery categories.
                                    </p>
                                </div>
                            </div>
                            <button
                                class="btn-amber btn-sm shortcut-anchor"
                                :title="
                                    getShortcutLabel(
                                        'recalculate-recipe-categories',
                                    )
                                "
                                :disabled="recipeCategoriesAction.busy"
                                @click="recalculateRecipeCategories"
                            >
                                {{
                                    recipeCategoriesAction.busy
                                        ? "Enqueuing…"
                                        : "Recalculate All Ingredient Categories"
                                }}
                                <ShortcutHint
                                    v-if="
                                        shortcutHintsVisible &&
                                        isShortcutEnabled(
                                            'recalculate-recipe-categories',
                                        )
                                    "
                                    :label="
                                        getHintLabel(
                                            'recalculate-recipe-categories',
                                        )
                                    "
                                />
                            </button>
                        </div>
                        <div
                            v-if="
                                recipeCategoriesAction.err ||
                                recipeCategoriesAction.ok
                            "
                            class="reindex-card-status"
                        >
                            <p
                                v-if="recipeCategoriesAction.err"
                                class="msg-error"
                            >
                                {{ recipeCategoriesAction.err }}
                            </p>
                            <p
                                v-if="recipeCategoriesAction.ok"
                                class="msg-ok"
                            >
                                {{ recipeCategoriesAction.ok }}
                            </p>
                        </div>
                    </div>

                    <!-- Delete Search Leftovers -->
                    <div class="reindex-card">
                        <div class="reindex-card-top">
                            <div class="reindex-card-header">
                                <span class="reindex-icon">&#x1F5D1;</span>
                                <div>
                                    <h3>Delete Search Leftovers</h3>
                                    <p class="reindex-card-desc">
                                        Remove orphaned vector embeddings and
                                        search chunks for notes and files that
                                        no longer exist.
                                    </p>
                                </div>
                            </div>
                            <button
                                class="btn-danger btn-sm shortcut-anchor"
                                :title="
                                    getShortcutLabel(
                                        'delete-search-leftovers',
                                    )
                                "
                                :disabled="searchLeftoversAction.busy"
                                @click="deleteSearchLeftovers"
                            >
                                {{
                                    searchLeftoversAction.busy
                                        ? "Cleaning…"
                                        : "Delete Search Leftovers"
                                }}
                                <ShortcutHint
                                    v-if="
                                        shortcutHintsVisible &&
                                        isShortcutEnabled(
                                            'delete-search-leftovers',
                                        )
                                    "
                                    :label="
                                        getHintLabel(
                                            'delete-search-leftovers',
                                        )
                                    "
                                />
                            </button>
                        </div>
                        <div
                            v-if="
                                searchLeftoversAction.err ||
                                searchLeftoversAction.ok
                            "
                            class="reindex-card-status"
                        >
                            <p
                                v-if="searchLeftoversAction.err"
                                class="msg-error"
                            >
                                {{ searchLeftoversAction.err }}
                            </p>
                            <p
                                v-if="searchLeftoversAction.ok"
                                class="msg-ok"
                            >
                                {{ searchLeftoversAction.ok }}
                            </p>
                        </div>
                    </div>
                </div>
            </section>

            <!-- Section: Remove Orphaned S3 Objects -->
            <section class="options-section">
                <h2 class="section-title">Remove Orphaned S3 Objects</h2>
                <p class="section-desc">
                    Delete S3 objects under <code>files/</code> that are no
                    longer referenced by the database. This frees storage
                    without affecting any notes or attachments.
                </p>
                <button
                    class="btn-danger btn-sm shortcut-anchor"
                    :title="getShortcutLabel('delete-unknown-s3')"
                    :disabled="unknownS3Action.busy"
                    @click="deleteUnknownS3"
                >
                    {{
                        unknownS3Action.busy
                            ? "Scanning…"
                            : "Delete Unknown S3 Files"
                    }}
                    <ShortcutHint
                        v-if="
                            shortcutHintsVisible &&
                            isShortcutEnabled('delete-unknown-s3')
                        "
                        :label="getHintLabel('delete-unknown-s3')"
                    />
                </button>
                <div v-if="deleteUnknownS3Result" class="status-block">
                    <div class="status-row">
                        <span class="status-label">Total deleted</span>
                        <code class="status-value">{{
                            deleteUnknownS3Result.deleted
                        }}</code>
                    </div>
                    <div
                        v-for="ep in deleteUnknownS3Result.by_endpoint"
                        :key="ep.endpoint"
                        class="status-row"
                    >
                        <span class="status-label">{{ ep.endpoint }}</span>
                        <span
                            class="status-badge"
                            :class="ep.error ? 'status-err' : 'status-ok'"
                        >
                            {{ ep.error ? "Error" : ep.deleted + " deleted" }}
                        </span>
                        <span
                            v-if="ep.error"
                            class="status-msg status-err-msg"
                            >{{ ep.error }}</span
                        >
                    </div>
                    <div
                        v-if="
                            deleteUnknownS3Result.errors &&
                            deleteUnknownS3Result.errors.length
                        "
                        class="status-row"
                    >
                        <span class="status-label">Errors</span>
                        <ul class="error-list">
                            <li
                                v-for="(e, i) in deleteUnknownS3Result.errors"
                                :key="i"
                            >
                                <code>{{ e }}</code>
                            </li>
                        </ul>
                    </div>
                </div>
                <p v-if="unknownS3Action.err" class="msg-error">
                    {{ unknownS3Action.err }}
                </p>
            </section>

            <!-- Section: Keyboard Shortcuts -->
            <section class="options-section">
                <h2 class="section-title">Keyboard Shortcuts</h2>
                <p class="section-desc">
                    Every global shortcut of the notes view and this options
                    page with its key combination.
                </p>
                <button
                    class="btn-ghost shortcut-anchor"
                    :title="getShortcutLabel('show-shortcuts')"
                    @click="showHotkeys = true"
                >
                    Show Keyboard Shortcuts
                    <ShortcutHint
                        v-if="shortcutHintsVisible"
                        :label="getHintLabel('show-shortcuts')"
                    />
                </button>
            </section>

            <!-- Section: Logout -->
            <section class="options-section options-section-logout">
                <button
                    class="btn-danger logout-btn shortcut-anchor"
                    :title="getShortcutLabel('logout')"
                    @click="doLogout"
                >
                    ⏻ Logout
                    <ShortcutHint
                        v-if="shortcutHintsVisible"
                        :label="getHintLabel('logout')"
                    />
                </button>
            </section>

            <KeyboardShortcutsHelpModal
                v-model="showHotkeys"
                :items="settingsShortcutItems"
            />
        </div>
    </div>
</template>

<script setup>
import { computed, onMounted, onUnmounted } from "vue";
import JobQueue from "../components/JobQueue.vue";
import { fmtMs, fmtSuccess, fmtLast } from "../jobSystem.js";
import ShortcutHint from "../components/ShortcutHint.vue";
import KeyboardShortcutsHelpModal from "../components/KeyboardShortcutsHelpModal.vue";
import {
    beginPasskeyRegistration,
    logout as apiLogout,
    triggerBackup as apiTriggerBackup,
    reindexNotes as apiReindexNotes,
    reindexOCR as apiReindexOCR,
    reindexAllOCR as apiReindexAllOCR,
    reindexSTT as apiReindexSTT,
    reindexAllSTT as apiReindexAllSTT,
    refreshAllAutoTags as apiRefreshAllAutoTags,
    recalculateRecipeCategories as apiRecalculateRecipeCategories,
    deleteUnknownS3Files as apiDeleteUnknownS3,
    deleteSearchLeftovers as apiDeleteSearchLeftovers,
    fetchPrinterStatus,
    fetchAIStatus,
    fetchServerStats,
    fetchJobStats,
} from "../api.js";
import {
    getOrCreateDevice,
    getMyName,
    setMyName,
} from "../device/store.js";
import {
    parseSharePayload,
    renderQR,
    scanQRFromCamera,
    sharePayloadText,
} from "../device/pairing.js";
import {
    cancelPairing as cancelTeleportPairing,
    pairingState as teleportPairingState,
    sendPairRequest,
} from "../device/teleport.js";
import { onJobChanged, onLiveReady } from "../liveEvents.js";
import { useKeyboardShortcuts } from "../composables/useKeyboardShortcuts.js";
import {
    combineShortcutHelpItems,
    createOptionsShortcutDefinitions,
} from "./optionsShortcuts.js";
import { formatBytes } from "../format.js";
import { useJobStats } from "../composables/useJobStats.js";
import { useDevicePairing } from "../composables/useDevicePairing.js";
import { useOptionsAdmin } from "../composables/useOptionsAdmin.js";

const props = defineProps({
    token: String,
    wsConnected: Boolean,
    wsLatency: Number,
    wsLatencyDetail: Object,
});
const tokenRef = computed(() => props.token);

const wsIndicatorTitle = computed(() => {
    if (!props.wsConnected) return "Disconnected";
    if (props.wsLatency == null) return "Connected";
    const parts = [`RTT ${props.wsLatency} ms`];
    if (props.wsLatencyDetail?.serverProcessingMs != null) {
        parts.push(`server ${props.wsLatencyDetail.serverProcessingMs} ms`);
    }
    return `Connected (${parts.join(", ")})`;
});
const emit = defineEmits(["logout", "back"]);

const {
    printerAction,
    printerStatus,
    checkPrinter,
    aiAction,
    aiStatus,
    checkAI,
    passkeyAction,
    regPasskeyOk,
    registerPasskey,
    backupAction,
    triggerBackup,
    reindexNotesAction,
    reindexNotes,
    reindexOCRAction,
    reindexOCR,
    reindexAllOCRAction,
    reindexAllOCR,
    reindexSTTAction,
    reindexSTT,
    reindexAllSTTAction,
    reindexAllSTT,
    autoTagsAction,
    refreshAllAutoTags,
    recipeCategoriesAction,
    recalculateRecipeCategories,
    searchLeftoversAction,
    deleteSearchLeftovers,
    unknownS3Action,
    deleteUnknownS3Result,
    deleteUnknownS3,
    serverStatsAction,
    serverStats,
    fetchStats,
} = useOptionsAdmin({
    token: tokenRef,
    api: {
        beginPasskeyRegistration,
        fetchPrinterStatus,
        fetchAIStatus,
        fetchServerStats,
        triggerBackup: apiTriggerBackup,
        reindexNotes: apiReindexNotes,
        reindexOCR: apiReindexOCR,
        reindexAllOCR: apiReindexAllOCR,
        reindexSTT: apiReindexSTT,
        reindexAllSTT: apiReindexAllSTT,
        refreshAllAutoTags: apiRefreshAllAutoTags,
        recalculateRecipeCategories: apiRecalculateRecipeCategories,
        deleteUnknownS3Files: apiDeleteUnknownS3,
        deleteSearchLeftovers: apiDeleteSearchLeftovers,
    },
    confirmAction: (message) => confirm(message),
});

const {
    myDeviceId,
    myName,
    myDeviceMsg,
    showQR,
    qrDataUrl,
    pairCode,
    pairing,
    scanning,
    pairOk,
    pairErr,
    scanCanvas,
    scanVideo,
    pairingState,
    pairingPending,
    shortFingerprint,
    saveMyName,
    toggleQR,
    copyShareCode,
    pairWithCode,
    scanQR,
    cancelPairing,
    initializeDevice,
} = useDevicePairing({
    getOrCreateDevice,
    getMyName,
    setMyName,
    parseSharePayload,
    renderQR,
    scanQRFromCamera,
    sharePayloadText,
    sendPairRequest,
    cancelPairing: cancelTeleportPairing,
    pairingState: teleportPairingState,
    writeClipboardText: (text) => navigator.clipboard.writeText(text),
});

function goBack() {
    if (showHotkeys.value) {
        showHotkeys.value = false;
        return;
    }
    emit("back");
}

function toggleHotkeysHelp() {
    showHotkeys.value = !showHotkeys.value;
}

const shortcutDefinitions = computed(() =>
    createOptionsShortcutDefinitions({
        actions: {
            printerAction,
            aiAction,
            backupAction,
            passkeyAction,
            reindexNotesAction,
            reindexOCRAction,
            reindexSTTAction,
            autoTagsAction,
            recipeCategoriesAction,
            unknownS3Action,
            searchLeftoversAction,
        },
        handlers: {
            toggleHotkeysHelp,
            goBack,
            checkPrinter,
            checkAI,
            triggerBackup,
            registerPasskey,
            reindexNotes,
            reindexOCR,
            reindexSTT,
            refreshAllAutoTags,
            recalculateRecipeCategories,
            deleteUnknownS3,
            deleteSearchLeftovers,
            doLogout,
        },
    }),
);

const {
    showHelp: showHotkeys,
    hintOverlayVisible: shortcutHintsVisible,
    helpItems: hotkeys,
    getHintLabel,
    getShortcutLabel,
    isShortcutEnabled,
} = useKeyboardShortcuts(shortcutDefinitions);

// The help modal on this page shows BOTH shortcut sets: the notes view's
// (static, from the shared catalog) and this page's own live bindings —
// the modal is reachable here via the settings button and Shift+?.
const settingsShortcutItems = computed(() =>
    combineShortcutHelpItems(hotkeys.value),
);

async function doLogout() {
    try {
        await apiLogout();
    } finally {
        emit("logout");
    }
}

const { jobStats, start: startJobStats, stop: stopJobStats } = useJobStats({
    token: tokenRef,
    fetchJobStats,
    onJobChanged,
    onLiveReady,
    setTimeoutFn: (fn, ms) => window.setTimeout(fn, ms),
    clearTimeoutFn: (id) => window.clearTimeout(id),
});

onMounted(async () => {
    startJobStats();
    fetchStats();
    await initializeDevice();
});

onUnmounted(() => {
    stopJobStats();
});
</script>

<style scoped src="./styles/optionsview.css"></style>
