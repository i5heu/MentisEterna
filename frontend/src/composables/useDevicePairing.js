import { computed, ref } from "vue";

// Devices & Teleport pairing state and workflows. Browser/device APIs are
// injected by the view; lifecycle initialization is exposed as initializeDevice.
export function useDevicePairing({
    getOrCreateDevice,
    getMyName,
    setMyName,
    parseSharePayload,
    renderQR,
    scanQRFromCamera,
    sharePayloadText,
    sendPairRequest,
    cancelPairing,
    pairingState,
    writeClipboardText,
}) {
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
            await writeClipboardText(text);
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

    async function initializeDevice() {
        try {
            const me = await getOrCreateDevice();
            myDeviceId.value = me.id;
            myName.value = getMyName();
        } catch {
            // Device identity unavailable (no WebCrypto); pairing stays disabled.
        }
    }

    return {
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
    };
}
