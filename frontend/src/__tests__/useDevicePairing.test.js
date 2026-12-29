import { ref } from "vue";
import { useDevicePairing } from "../composables/useDevicePairing.js";

function createHarness(overrides = {}) {
    const api = {
        getOrCreateDevice: jest.fn().mockResolvedValue({
            id: "abcdef1234567890",
        }),
        getMyName: jest.fn(() => "Browser"),
        setMyName: jest.fn(),
        parseSharePayload: jest.fn(async (text) => ({ text })),
        renderQR: jest.fn().mockResolvedValue("data:qr"),
        scanQRFromCamera: jest.fn().mockResolvedValue("scanned-payload"),
        sharePayloadText: jest.fn().mockResolvedValue("share-code"),
        sendPairRequest: jest.fn().mockResolvedValue(undefined),
        cancelPairing: jest.fn(),
        pairingState: ref({ state: "idle" }),
        writeClipboardText: jest.fn().mockResolvedValue(undefined),
        ...overrides,
    };
    return { ...api, device: useDevicePairing(api) };
}

describe("useDevicePairing identity", () => {
    it("initializes the device id and name", async () => {
        const h = createHarness();
        await h.device.initializeDevice();

        expect(h.device.myDeviceId.value).toBe("abcdef1234567890");
        expect(h.device.myName.value).toBe("Browser");
    });

    it("leaves pairing disabled when device identity is unavailable", async () => {
        const h = createHarness({
            getOrCreateDevice: jest.fn().mockRejectedValue(new Error("no crypto")),
        });
        await h.device.initializeDevice();

        expect(h.device.myDeviceId.value).toBe("");
        expect(h.device.myName.value).toBe("");
    });

    it("formats fingerprints and saves the device name", () => {
        const h = createHarness();
        expect(h.device.shortFingerprint("abcdef1234567890")).toBe(
            "abcdef12…34567890",
        );
        expect(h.device.shortFingerprint("")).toBe("");

        h.device.myName.value = "Work browser";
        h.device.saveMyName();
        expect(h.setMyName).toHaveBeenCalledWith("Work browser");
        expect(h.device.myDeviceMsg.value).toBe("Device name saved.");
    });
});

describe("useDevicePairing QR and clipboard", () => {
    it("renders and hides the pairing QR", async () => {
        const h = createHarness();
        await h.device.toggleQR();

        expect(h.renderQR).toHaveBeenCalledWith("share-code");
        expect(h.device.qrDataUrl.value).toBe("data:qr");
        expect(h.device.showQR.value).toBe(true);

        await h.device.toggleQR();
        expect(h.device.showQR.value).toBe(false);
        expect(h.renderQR).toHaveBeenCalledTimes(1);
    });

    it("copies the share code and surfaces clipboard failures", async () => {
        const h = createHarness();
        await h.device.copyShareCode();
        expect(h.writeClipboardText).toHaveBeenCalledWith("share-code");
        expect(h.device.myDeviceMsg.value).toBe(
            "Pairing code copied to clipboard.",
        );

        const failing = createHarness({
            writeClipboardText: jest.fn().mockRejectedValue(new Error("denied")),
        });
        await failing.device.copyShareCode();
        expect(failing.device.pairErr.value).toBe("denied");
        expect(failing.device.myDeviceMsg.value).toBe("");
    });

    it("scans with the registered canvas and video elements", async () => {
        const h = createHarness();
        const canvas = {};
        const video = {};
        h.device.scanCanvas.value = canvas;
        h.device.scanVideo.value = video;

        await h.device.scanQR();

        expect(h.scanQRFromCamera).toHaveBeenCalledWith(canvas, video);
        expect(h.parseSharePayload).toHaveBeenCalledWith("scanned-payload");
        expect(h.sendPairRequest).toHaveBeenCalledWith({
            text: "scanned-payload",
        });
        expect(h.device.scanning.value).toBe(false);
    });

    it("reports when a scan finds no QR code", async () => {
        const h = createHarness({
            scanQRFromCamera: jest.fn().mockResolvedValue(null),
        });
        await h.device.scanQR();

        expect(h.device.pairErr.value).toBe("No QR code found.");
        expect(h.sendPairRequest).not.toHaveBeenCalled();
        expect(h.device.scanning.value).toBe(false);
    });
});

describe("useDevicePairing pairing state", () => {
    it("trims and submits a pairing code, then clears it", async () => {
        const h = createHarness();
        h.device.pairCode.value = "  payload  ";
        await h.device.pairWithCode();

        expect(h.parseSharePayload).toHaveBeenCalledWith("payload");
        expect(h.sendPairRequest).toHaveBeenCalledWith({ text: "payload" });
        expect(h.device.pairCode.value).toBe("");
        expect(h.device.pairing.value).toBe(false);
    });

    it("surfaces pairing errors and always clears the busy flag", async () => {
        const h = createHarness({
            parseSharePayload: jest.fn().mockRejectedValue(new Error("bad code")),
        });
        h.device.pairCode.value = "bad";
        await h.device.pairWithCode();

        expect(h.device.pairErr.value).toBe("bad code");
        expect(h.device.pairCode.value).toBe("bad");
        expect(h.device.pairing.value).toBe(false);
    });

    it("tracks pending state and exposes the injected cancel action", () => {
        const h = createHarness();
        expect(h.device.pairingPending.value).toBe(false);
        h.pairingState.value = { state: "pending" };
        expect(h.device.pairingPending.value).toBe(true);
        expect(h.device.cancelPairing).toBe(h.cancelPairing);
    });
});
