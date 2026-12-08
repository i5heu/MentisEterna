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
import { computed, onMounted, onUnmounted, ref } from "vue";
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
    cancelPairing,
    pairingState,
    sendPairRequest,
} from "../device/teleport.js";
import { onJobChanged, onLiveReady } from "../liveEvents.js";
import { useKeyboardShortcuts } from "../composables/useKeyboardShortcuts.js";
import { notesShortcutHelpItems } from "../shortcutCatalog.js";
import { useAdminAction } from "../composables/useAdminAction.js";

const props = defineProps({
    token: String,
    wsConnected: Boolean,
    wsLatency: Number,
    wsLatencyDetail: Object,
});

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

// Printer / AI status: busy/err via useAdminAction, payload kept locally.
const printerAction = useAdminAction({ fallbackError: "Failed to check printer status" });
const printerStatus = ref(null);
const aiAction = useAdminAction({ fallbackError: "Failed to check AI status" });
const aiStatus = ref(null);

// Passkey
const passkeyAction = useAdminAction({ fallbackError: "Registration failed" });
const regPasskeyOk = ref(false);

// Backup
const backupAction = useAdminAction({ fallbackError: "Backup failed" });

// Reindex
const reindexNotesAction = useAdminAction({ fallbackError: "Re-index failed" });
const reindexOCRAction = useAdminAction({ fallbackError: "Re-index OCR failed" });
const reindexAllOCRAction = useAdminAction({ fallbackError: "Re-index all OCR failed" });
const reindexSTTAction = useAdminAction({ fallbackError: "Re-index STT failed" });
const reindexAllSTTAction = useAdminAction({ fallbackError: "Re-index all STT failed" });
const autoTagsAction = useAdminAction({ fallbackError: "Auto-tag refresh failed" });
const recipeCategoriesAction = useAdminAction({ fallbackError: "Ingredient category recalculation failed" });

// Delete search leftovers
const searchLeftoversAction = useAdminAction({ fallbackError: "Search leftover cleanup failed" });

// Delete unknown S3 files
const unknownS3Action = useAdminAction({ fallbackError: "S3 cleanup failed" });
const deleteUnknownS3Result = ref(null);

// Server stats
const serverStatsAction = useAdminAction({ fallbackError: "Failed to load server stats" });
const serverStats = ref(null);

	// Devices & Teleport
	const myDeviceId = ref("");
	const myName = ref("");
	const myDeviceMsg = ref("");
	const showQR = ref(false);
	const qrDataUrl = ref("");
	const pairCode = ref("");
	const pairing = ref(false);
	const scanning = ref(false);
	const pairOk = ref("");
	const pairErr = ref("");
	const scanCanvas = ref(null);
	const scanVideo = ref(null);

	function shortFingerprint(id) {
		if (!id) return "";
		return id.slice(0, 8) + "…" + id.slice(-8);
	}

	function saveMyName() {
		setMyName(myName.value);
		myDeviceMsg.value = "Device name saved.";
	}

	async function toggleQR() {
		myDeviceMsg.value = "";
		if (showQR.value) {
			showQR.value = false;
			return;
		}
		try {
			qrDataUrl.value = await renderQR(await sharePayloadText());
			showQR.value = true;
		} catch (e) {
			pairErr.value = e.message || "QR render failed";
		}
	}

	async function copyShareCode() {
		pairErr.value = "";
		myDeviceMsg.value = "";
		try {
			const text = await sharePayloadText();
			await navigator.clipboard.writeText(text);
			myDeviceMsg.value = "Pairing code copied to clipboard.";
		} catch (e) {
			myDeviceMsg.value = "";
			pairErr.value = e.message || "Clipboard copy failed";
		}
	}

	async function startPairingWith(payload) {
		await sendPairRequest(payload);
		pairOk.value = "";
		pairErr.value = "";
	}

	async function pairWithCode() {
		pairErr.value = "";
		pairOk.value = "";
		pairing.value = true;
		try {
			const payload = await parseSharePayload(pairCode.value.trim());
			await startPairingWith(payload);
			pairCode.value = "";
		} catch (e) {
			pairErr.value = e.message || "Pairing failed";
		} finally {
			pairing.value = false;
		}
	}

	async function scanQR() {
		pairErr.value = "";
		pairOk.value = "";
		scanning.value = true;
		try {
			const text = await scanQRFromCamera(
				scanCanvas.value,
				scanVideo.value,
			);
			if (text) {
				const payload = await parseSharePayload(text);
				await startPairingWith(payload);
			} else {
				pairErr.value = "No QR code found.";
			}
		} catch (e) {
			pairErr.value = e.message || "Camera scan failed";
		} finally {
			scanning.value = false;
		}
	}

	const pairingPending = computed(
		() => pairingState.value?.state === "pending",
	);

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

const shortcutDefinitions = computed(() => [
    {
        id: "show-shortcuts",
        description: "Toggle keyboard shortcuts help",
        hintKey: "K",
        keys: ["Shift+?"],
        allowInInput: true,
        handler: () => toggleHotkeysHelp(),
    },
    {
        id: "back-to-notes",
        description: "Back to notes",
        hintKey: "H",
        keys: ["Escape", "Mod+,"],
        allowInInput: true,
        handler: () => goBack(),
    },
    {
        id: "check-printer",
        description: "Check printer connection",
        hintKey: "P",
        allowInInput: true,
        enabled: () => !printerAction.busy,
        handler: () => checkPrinter(),
    },
    {
        id: "check-ai",
        description: "Test AI connection",
        hintKey: "A",
        allowInInput: true,
        enabled: () => !aiAction.busy,
        handler: () => checkAI(),
    },
    {
        id: "trigger-backup",
        description: "Create a backup now",
        hintKey: "B",
        allowInInput: true,
        enabled: () => !backupAction.busy,
        handler: () => triggerBackup(),
    },
    {
        id: "register-passkey",
        description: "Register a passkey",
        hintKey: "R",
        allowInInput: true,
        enabled: () => !passkeyAction.busy,
        handler: () => registerPasskey(),
    },
    {
        id: "reindex-notes",
        description: "Re-index all notes",
        hintKey: "N",
        allowInInput: true,
        enabled: () => !reindexNotesAction.busy,
        handler: () => reindexNotes(),
    },
    {
        id: "reindex-ocr",
        description: "Re-index OCR files",
        hintKey: "O",
        allowInInput: true,
        enabled: () => !reindexOCRAction.busy,
        handler: () => reindexOCR(),
    },
    {
        id: "reindex-stt",
        description: "Re-index STT files",
        hintKey: "T",
        allowInInput: true,
        enabled: () => !reindexSTTAction.busy,
        handler: () => reindexSTT(),
    },
    {
        id: "refresh-auto-tags",
        description: "Refresh all auto tags",
        hintKey: "U",
        allowInInput: true,
        enabled: () => !autoTagsAction.busy,
        handler: () => refreshAllAutoTags(),
    },
    {
        id: "recalculate-recipe-categories",
        description: "Recalculate all recipe ingredient categories",
        hintKey: "G",
        allowInInput: true,
        enabled: () => !recipeCategoriesAction.busy,
        handler: () => recalculateRecipeCategories(),
    },
    {
        id: "delete-unknown-s3",
        description: "Delete unknown S3 files",
        hintKey: "D",
        allowInInput: true,
        enabled: () => !unknownS3Action.busy,
        handler: () => deleteUnknownS3(),
    },
    {
        id: "delete-search-leftovers",
        description: "Delete orphaned search embeddings and chunks",
        hintKey: "X",
        allowInInput: true,
        enabled: () => !searchLeftoversAction.busy,
        handler: () => deleteSearchLeftovers(),
    },
    {
        id: "logout",
        description: "Log out",
        hintKey: "L",
        allowInInput: true,
        handler: () => doLogout(),
    },
]);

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
const settingsShortcutItems = computed(() => [
    ...notesShortcutHelpItems({ excludeIds: ["show-shortcuts"] }),
    ...hotkeys.value.map((item) => ({
        ...item,
        group: "Options Page",
    })),
]);

async function registerPasskey() {
    regPasskeyOk.value = false;
    const done = await passkeyAction.run(
        () => beginPasskeyRegistration(props.token).then(() => true),
        {
            mapError: (e) =>
                e.name === "NotAllowedError" || e.message?.includes("NotAllowed")
                    ? "Cancelled."
                    : e.message || "Registration failed",
        },
    );
    regPasskeyOk.value = done === true;
}

async function checkPrinter() {
    printerStatus.value = await printerAction.run(() => fetchPrinterStatus(props.token));
}

async function checkAI() {
    aiStatus.value = await aiAction.run(() => fetchAIStatus(props.token));
}

async function triggerBackup() {
    await backupAction.run(
        async () => {
            const res = await apiTriggerBackup(props.token);
            return `Backup queued (run #${res.run_id}). Check the job queue for progress.`;
        },
        { okTtlMs: 10000 },
    );
}

async function reindexNotes() {
    await reindexNotesAction.run(
        async () => (await apiReindexNotes(props.token)).message,
        { okTtlMs: 10000 },
    );
}

async function reindexOCR() {
    await reindexOCRAction.run(
        async () => (await apiReindexOCR(props.token)).message,
        { okTtlMs: 10000 },
    );
}

async function reindexSTT() {
    await reindexSTTAction.run(
        async () => (await apiReindexSTT(props.token)).message,
        { okTtlMs: 10000 },
    );
}

async function reindexAllOCR() {
    if (!confirm("⚠️ This will re-index ALL OCR files, even those already indexed. This may take a long time and consume API resources. Continue?")) {
        return;
    }
    await reindexAllOCRAction.run(
        async () => (await apiReindexAllOCR(props.token)).message,
        { okTtlMs: 10000 },
    );
}

async function reindexAllSTT() {
    if (!confirm("⚠️ This will re-index ALL STT files, even those already indexed. This may take a long time and consume API resources. Continue?")) {
        return;
    }
    await reindexAllSTTAction.run(
        async () => (await apiReindexAllSTT(props.token)).message,
        { okTtlMs: 10000 },
    );
}

async function refreshAllAutoTags() {
    await autoTagsAction.run(
        async () => {
            const res = await apiRefreshAllAutoTags(props.token);
            return (
                res.message ||
                `Auto-tag refresh queued (run #${res.run_id}). Check the job queue for progress.`
            );
        },
        { okTtlMs: 10000 },
    );
}

async function recalculateRecipeCategories() {
    await recipeCategoriesAction.run(
        async () => (await apiRecalculateRecipeCategories(props.token)).message,
        { okTtlMs: 10000 },
    );
}

async function deleteUnknownS3() {
    deleteUnknownS3Result.value = await unknownS3Action.run(() => apiDeleteUnknownS3(props.token));
}

async function deleteSearchLeftovers() {
    await searchLeftoversAction.run(async () => {
        const res = await apiDeleteSearchLeftovers(props.token);
        const parts = [];
        for (const [key, count] of Object.entries(res)) {
            if (count > 0) parts.push(`${key}: ${count}`);
        }
        return parts.length > 0
            ? "Removed: " + parts.join(", ")
            : "No orphans found — everything is clean.";
    });
}

async function doLogout() {
    try {
        await apiLogout();
    } finally {
        emit("logout");
    }
}

function formatBytes(bytes) {
    if (bytes == null || bytes < 0) return "N/A";
    if (bytes === 0) return "0 B";
    const units = ["B", "KB", "MB", "GB", "TB"];
    const i = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1);
    const val = bytes / Math.pow(1024, i);
    return val.toFixed(val < 10 ? 1 : 0) + " " + units[i];
}

async function fetchStats() {
    serverStats.value = await serverStatsAction.run(() => fetchServerStats(props.token));
}

// --- Job system stats ---
const jobStats = ref(null);
let jobStatsTimer = null;
const liveOffs = [];

async function loadJobStats() {
    try {
        jobStats.value = await fetchJobStats(props.token);
    } catch {
        // Job stats are best-effort; the queue still shows below.
    }
}

// Event-driven job-stats refresh: lifecycle events and connection
// (re)establish trigger the debounced reload — no polling, the bus
// guarantees delivery.
function scheduleJobStats() {
    if (jobStatsTimer) return;
    jobStatsTimer = window.setTimeout(() => {
        jobStatsTimer = null;
        loadJobStats();
    }, 500);
}

onMounted(async () => {
    loadJobStats();
    liveOffs.push(onJobChanged(scheduleJobStats));
    liveOffs.push(onLiveReady(scheduleJobStats));
    fetchStats();
    try {
        const me = await getOrCreateDevice();
        myDeviceId.value = me.id;
        myName.value = getMyName();
    } catch {
        // Device identity unavailable (no WebCrypto); pairing stays disabled.
    }
});

onUnmounted(() => {
    while (liveOffs.length) {
        liveOffs.pop()();
    }
    if (jobStatsTimer) {
        window.clearTimeout(jobStatsTimer);
        jobStatsTimer = null;
    }
});
</script>

<style scoped>
.shortcut-anchor {
    position: relative;
}

.options-wrap {
    min-height: 100vh;
    display: flex;
    align-items: flex-start;
    justify-content: center;
    padding: 2rem 1rem;
}

.options-card {
    background: var(--panel-bg);
    border: 1px solid var(--border-color);
    border-radius: 4px;
    padding: 2rem;
    width: 100%;
    max-width: 700px;
}

.options-header {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
    margin-bottom: 2rem;
    padding-bottom: 1rem;
    border-bottom: 1px solid var(--border-color);
}

.options-header-top {
    display: flex;
    align-items: center;
    justify-content: space-between;
}

.options-title {
    font-size: 1.5rem;
    font-weight: 700;
    color: var(--header-title-color);
    letter-spacing: 0.03em;
    margin: 0;
}

.back-btn {
    font-size: 0.85rem;
}

/* Sections */
.options-section {
    margin-bottom: 2rem;
    padding-bottom: 1.5rem;
    border-bottom: 1px solid var(--border-color);
}

.options-section:last-of-type {
    border-bottom: none;
    margin-bottom: 1rem;
}

.section-title {
    font-size: 1rem;
    font-weight: 600;
    color: var(--font-color);
    margin-bottom: 0.35rem;
}

.section-desc {
    font-size: 0.8rem;
    color: var(--font-color-secondary);
    margin-bottom: 0.75rem;
    line-height: 1.5;
}

/* Status block (used by Printer & AI API sections) */
.status-block {
    margin-top: 0.75rem;
    background: var(--raised-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
    padding: 0.75rem 1rem;
}

.status-row {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 0.75rem;
    padding: 0.4rem 0;
    border-bottom: 1px solid var(--border-color);
}

.status-row:last-child {
	border-bottom: none;
}

.stats-total {
	border-top: 2px solid var(--border-color);
	margin-top: 0.3rem;
	padding-top: 0.6rem;
}

.stats-total .status-label {
	font-weight: 600;
	color: var(--font-color);
}

.status-label {
    font-size: 0.8rem;
    font-weight: 500;
    color: var(--font-color-secondary);
    flex-shrink: 0;
    min-width: 100px;
}

.status-value {
    font-size: 0.8rem;
    color: var(--font-color);
    text-align: right;
    word-break: break-all;
}

.status-badge {
    display: inline-block;
    font-size: 0.75rem;
    font-weight: 600;
    padding: 2px 8px;
    border-radius: 4px;
    text-transform: uppercase;
    letter-spacing: 0.03em;
}

.status-ok {
    background: rgba(74, 222, 128, 0.12);
    color: var(--accent-teal);
}

.status-err {
    background: rgba(248, 113, 113, 0.12);
    color: var(--heading-color);
}

.status-msg {
    font-size: 0.78rem;
    text-align: right;
    word-break: break-all;
    line-height: 1.5;
}

.status-err-msg {
    color: var(--heading-color);
}

/* Messages */
.msg-info {
    color: var(--font-color-secondary);
    font-size: 0.8rem;
    margin: 0;
    display: flex;
    align-items: center;
    gap: 0.5rem;
    flex-wrap: wrap;
}

/* QR scanner camera preview (Devices & Teleport): visible only while a
   scan is running; frames come from getUserMedia. Sized so the layout
   does not jump when the stream attaches. */
.scan-video {
    display: block;
    width: 100%;
    max-width: 360px;
    aspect-ratio: 4 / 3;
    object-fit: cover;
    background: var(--raised-bg);
    border: 1px solid var(--border-color);
    border-radius: 4px;
    margin-top: 0.6rem;
}

.scan-hint {
    margin-top: 0.4rem;
}

.msg-error {
    color: var(--heading-color);
    font-size: 0.8rem;
    margin: 0;
}

.msg-ok {
    color: var(--accent-teal);
    font-size: 0.8rem;
    margin: 0;
}

/* Job queue embedded in card */
.job-stats {
    margin-bottom: 14px;
}

.job-stats-chips {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
    margin-bottom: 10px;
}

.stat-chip {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 3px 8px;
    font-size: 11px;
    border: 1px solid var(--border-color);
    border-radius: 2px;
    background: var(--raised-bg);
    color: var(--font-color-secondary);
    text-transform: uppercase;
    letter-spacing: 0.04em;
}

.job-defs-wrap {
    overflow-x: auto;
    border: 1px solid var(--border-color);
    border-radius: 4px;
    background: var(--panel-bg);
}

.job-defs {
    width: 100%;
    border-collapse: collapse;
    font-size: 12px;
}

.job-defs th {
    text-align: left;
    padding: 6px 10px;
    font-size: 10px;
    text-transform: uppercase;
    letter-spacing: 0.06em;
    color: var(--font-color-secondary);
    border-bottom: 1px solid var(--border-color);
    white-space: nowrap;
}

.job-defs td {
    padding: 6px 10px;
    border-bottom: 1px solid var(--border-color);
    color: var(--font-color);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    max-width: 260px;
}

.job-defs tr:last-child td {
    border-bottom: none;
}

.job-defs .num {
    text-align: right;
    font-variant-numeric: tabular-nums;
    color: var(--font-color-secondary);
}

.job-defs th.num {
    text-align: right;
}

.job-def-id {
    color: var(--font-color-secondary);
    margin-right: 4px;
}

.job-def-sched {
    color: var(--font-color-secondary);
}

.job-def-last {
    max-width: 280px;
}

.last-done {
    color: var(--accent-teal);
}

.last-errored {
    color: var(--heading-color);
}

.last-cancelled {
    color: var(--font-color-secondary);
}

.job-queue-embed {
    margin-top: 0.5rem;
}

/* Error list */
.error-list {
    margin: 0;
    padding-left: 1.25rem;
    font-size: 0.8rem;
}

.error-list li {
    margin: 0;
}

/* Reindex grid */
.reindex-grid {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
    margin-top: 0.75rem;
}

.reindex-card {
    display: flex;
    flex-direction: column;
    gap: 0.65rem;
    background: var(--raised-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
    padding: 0.75rem 1rem;
}

.reindex-card-top {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 1rem;
    width: 100%;
}

.reindex-card-actions {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    flex-shrink: 0;
}

.reindex-card-header {
    display: flex;
    align-items: center;
    gap: 0.6rem;
    flex: 1;
    min-width: 0;
}

.reindex-icon {
    font-size: 1.4rem;
    flex-shrink: 0;
}

.reindex-card h3 {
    font-size: 0.85rem;
    font-weight: 600;
    color: var(--font-color);
    margin: 0 0 2px;
}

.reindex-card-desc {
    font-size: 0.75rem;
    color: var(--font-color-secondary);
    margin: 0;
    line-height: 1.4;
}

.reindex-card-status {
    width: 100%;
    display: flex;
    flex-direction: column;
    gap: 0.35rem;
    padding-left: 2rem;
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

.device-name-input {
    flex: 1;
    max-width: 220px;
    background: var(--raised-bg);
    border: 1px solid var(--border-color);
    border-radius: 3px;
    color: var(--font-color);
    font-size: 0.8rem;
    padding: 0.3rem 0.5rem;
}

.device-fp {
    word-break: break-all;
}

.device-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
    margin-top: 0.5rem;
}

.device-qr {
    display: block;
    width: 256px;
    height: 256px;
    margin-top: 0.6rem;
    border: 1px solid var(--border-color);
    border-radius: 3px;
}

.pair-code-input {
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

/* Logout */
.options-section-logout {
    text-align: center;
    border-bottom: none;
}

.logout-btn {
    padding: 0.6rem 2rem;
    font-size: 0.95rem;
}

.ws-indicator {
    display: inline-flex;
    align-items: center;
    gap: 0.3rem;
    font-size: 0.75rem;
    color: var(--font-color-secondary);
}

.ws-dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    display: inline-block;
    flex-shrink: 0;
    transition: background 0.3s;
}

.ws-indicator.connected .ws-dot {
    background: #22c55e;
    box-shadow: 0 0 4px #22c55e;
}

.ws-indicator.disconnected .ws-dot {
    background: #ef4444;
    box-shadow: 0 0 4px #ef4444;
}

.ws-latency {
    font-variant-numeric: tabular-nums;
}

@media (max-width: 600px) {
    /* Phone tap-target floor (matches the notes-view mobile block):
       non-compact buttons and form controls get at least 2.5rem. */
    .options-wrap button:not(.btn-sm) {
        min-height: 2.5rem;
    }
    .options-wrap input:not([type="checkbox"]):not([type="radio"]):not([type="file"]),
    .options-wrap select,
    .options-wrap textarea {
        min-height: 2.5rem;
    }

    .options-card {
        padding: 1.25rem;
    }

    .reindex-card-top {
        flex-direction: column;
        align-items: flex-start;
        gap: 0.5rem;
    }

    .reindex-card button {
        align-self: flex-end;
    }

    .reindex-card-status {
        padding-left: 0;
    }

    .options-wrap {
        padding: 1rem;
    }
    .status-row {
        flex-direction: column;
        align-items: stretch;
    }
    .status-label {
        min-width: 0;
    }
    .status-value,
    .status-msg {
        text-align: left;
    }
}
</style>
