// Device channel & teleport: pair two browser profiles (mutual-consent
// handshake through the real relay), send an E2E-encrypted text while both
// are online, then close the target and verify the offline queue delivers
// on reconnect (at-least-once drain).

import { openApp } from "../lib/app.mjs";
import { assert, assertEventually } from "../lib/report.mjs";

// The exact share payload device/pairing.js produces (v1, name, id, pub),
// reconstructed in-page from localStorage so no clipboard read is needed.
const BUILD_PAYLOAD = `
    (async () => {
        const key = JSON.parse(localStorage.getItem("mentis.device.key"));
        const name = localStorage.getItem("mentis.device.name") || "";
        const digest = await crypto.subtle.digest(
            "SHA-256",
            new TextEncoder().encode(JSON.stringify(key.publicKeyJwk)),
        );
        const id = [...new Uint8Array(digest)]
            .map((b) => b.toString(16).padStart(2, "0"))
            .join("");
        return JSON.stringify({ v: 1, name, id, pub: key.publicKeyJwk });
    })()
`;

export default {
    name: "teleport",
    async run(ctx) {
        const { page: a, u } = ctx;

        // clipboard permissions for the copy/read buttons on both contexts
        await ctx.browser
            .defaultBrowserContext()
            .overridePermissions(ctx.baseUrl, ["clipboard-read", "clipboard-write"]);

        const b = await ctx.openDevice();
        await b.context.overridePermissions(ctx.baseUrl, ["clipboard-read", "clipboard-write"]);
        const msg1 = `teleport hello ${u("m")}`;
        const msg2 = `offline queued ${u("m")}`;

        await ctx.test("This device card: name, fingerprint, QR, copy code", async () => {
            await openOptions(a);
            await a.type("input.device-name-input", "Device A");
            await a.evaluate(() => {
                document
                    .querySelector("input.device-name-input")
                    .dispatchEvent(new Event("change", { bubbles: true }));
            });
            await assertEventually(
                async () =>
                    a.evaluate(
                        () => (document.querySelector("code.device-fp")?.textContent || "").length >= 10,
                    ),
                { msg: "device fingerprint not shown" },
            );
            // QR renders as a PNG data URL
            await a.evaluate(() => {
                const btn = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.trim() === "Show QR",
                );
                btn.click();
            });
            await assertEventually(
                async () =>
                    a.evaluate(
                        () =>
                            (document.querySelector("img.device-qr")?.src || "").startsWith("data:image/png"),
                    ),
                { msg: "pairing QR did not render" },
            );
            // NOTE: "Copy code" is not asserted — snap-confined headless
            // Chromium's clipboard.writeText can hang without resolving, and
            // the pairing code used below is reconstructed from localStorage
            // (exactly what sharePayloadText produces).
        });

        let code = null;
        await ctx.test("pairing request reaches the target's confirm modal", async () => {
            code = await a.evaluate(BUILD_PAYLOAD);
            // B names itself, then pastes A's code and sends the request
            await openOptions(b.page);
            await b.page.type("input.device-name-input", "Device B");
            await b.page.evaluate(() => {
                document
                    .querySelector("input.device-name-input")
                    .dispatchEvent(new Event("change", { bubbles: true }));
            });
            await b.page.type("textarea.pair-code-input", code);
            await b.page.evaluate(() => {
                const btn = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.trim() === "Pair with code",
                );
                btn.click();
            });
            await assertEventually(
                async () =>
                    b.page.evaluate(
                        () =>
                            [...document.querySelectorAll("p.msg-info")].some((x) =>
                                x.textContent.includes("Waiting for Device A to confirm"),
                            ),
                    ),
                { msg: "B did not enter the pending state" },
            );
            // A sees the global PairRequestModal
            await assertEventually(
                async () =>
                    a.evaluate(
                        () =>
                            [...document.querySelectorAll(".pair-request-text")].some((x) =>
                                x.textContent.includes("Device B"),
                            ),
                    ),
                { msg: "A's pairing confirmation modal did not appear", timeout: 30000 },
            );
        });

        await ctx.test("accepting connects both devices", async () => {
            await a.evaluate(() => {
                const btn = [...document.querySelectorAll(".pair-actions button")].find(
                    (x) => x.textContent.includes("Accept & connect"),
                );
                btn.click();
            });
            await assertEventually(
                async () =>
                    b.page.evaluate(
                        () =>
                            [...document.querySelectorAll("p.msg-ok")].some((x) =>
                                x.textContent.includes("Connected to Device A"),
                            ),
                    ),
                { msg: "B did not report a successful pairing" },
            );
        });

        await ctx.test("both sides list each other in the teleport modal", async () => {
            await backToNotes(a);
            await openTeleport(a);
            await assertEventually(
                async () =>
                    a.evaluate(
                        () =>
                            [...document.querySelectorAll(".peer-row")].some(
                                (x) => x.textContent.includes("Device B"),
                            ),
                    ),
                { msg: "A's teleport modal does not list Device B" },
            );
            await backToNotes(b.page);
            await openTeleport(b.page); // stays open: the inbox handler only lives while mounted
            await assertEventually(
                async () =>
                    b.page.evaluate(
                        () =>
                            [...document.querySelectorAll(".peer-row")].some(
                                (x) => x.textContent.includes("Device A"),
                            ),
                    ),
                { msg: "B's teleport modal does not list Device A" },
            );
        });

        await ctx.test("online teleport: text is delivered and lands in the inbox", async () => {
            await a.type("textarea.teleport-text", msg1);
            await a.evaluate(() => {
                const btn = [...document.querySelectorAll(".teleport-peer button")].find(
                    (x) => x.textContent.trim() === "Send text",
                );
                btn.click();
            });
            await assertEventually(
                async () =>
                    a.evaluate(
                        () =>
                            [...document.querySelectorAll(".teleport-progress")].some((x) =>
                                x.textContent.includes("Delivered"),
                            ),
                    ),
                { msg: "A's send did not report Delivered", timeout: 30000 },
            );
            await assertEventually(
                async () =>
                    b.page.evaluate(
                        (m) =>
                            [...document.querySelectorAll(".incoming-item")].some((x) =>
                                x.textContent.includes(m),
                            ),
                        msg1,
                    ),
                { msg: "B's inbox did not receive the message", timeout: 30000 },
            );
        });

        await ctx.test("GET /devices sees both devices", async () => {
            const devices = await a.evaluate(async () => {
                const r = await fetch("/devices", { credentials: "include" });
                return (await r.json()).devices || [];
            });
            assert(devices.length >= 2, `expected ≥2 registered devices, got ${devices.length}`);
            assert(
                devices.some((d) => d.online),
                "no online device reported",
            );
        });

        await ctx.test("offline send is queued and the queue drains on reconnect", async () => {
            // B goes offline (page closed; context + identity stay)
            await b.page.close();
            await assertEventually(
                async () =>
                    a.evaluate(
                        () =>
                            [...document.querySelectorAll(".peer-status-dot")].some(
                                (x) => x.classList.contains("peer-offline"),
                            ),
                    ),
                { msg: "A did not observe B going offline", timeout: 30000 },
            );
            // A queues a message to the offline device
            await a.evaluate(() => {
                const t = document.querySelector("textarea.teleport-text");
                t.value = "";
            });
            await a.type("textarea.teleport-text", msg2);
            await a.evaluate(() => {
                const btn = [...document.querySelectorAll(".teleport-peer button")].find(
                    (x) => x.textContent.trim() === "Send text",
                );
                btn.click();
            });
            await assertEventually(
                async () =>
                    a.evaluate(
                        () =>
                            [...document.querySelectorAll(".teleport-progress")].some((x) =>
                                x.textContent.includes("Queued"),
                            ),
                    ),
                { msg: "offline send did not report Queued", timeout: 30000 },
            );
            // The offline queue holds the chunk server-side
            const queuedBefore = await a.evaluate(async () => {
                const r = await fetch("/devices", { credentials: "include" });
                return (await r.json()).devices || [];
            });
            assert(
                queuedBefore.some((d) => d.queued >= 1),
                `no device reported a queued message: ${JSON.stringify(queuedBefore.map((d) => d.queued))}`,
            );
            // B reconnects from a fresh page in the same context (same device
            // identity): the hello drain delivers the queued frame. The
            // assembled inbox item only appears when the teleport modal is
            // open at completion — the boot-time drain lands before any modal
            // can open (documented drop), so the observable contract here is
            // the queue emptying server-side.
            const bp = await b.context.newPage();
            await bp.setViewport({ width: 1440, height: 900 });
            await openApp(bp, ctx.baseUrl);
            await assertEventually(
                async () =>
                    a.evaluate(async () => {
                        const r = await fetch("/devices", { credentials: "include" });
                        const devices = (await r.json()).devices || [];
                        return devices.every((d) => d.queued === 0);
                    }),
                { msg: "queue did not drain after reconnect", timeout: 60000, interval: 1000 },
            );
        });

        async function openOptions(p) {
            await p.evaluate(() => {
                const btn = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.includes("⚙"),
                );
                btn.click();
            });
            await p.waitForSelector(".options-wrap", { timeout: 15000 });
            await p.waitForSelector("input.device-name-input", { timeout: 15000 });
        }
        async function backToNotes(p) {
            await p.evaluate(() => {
                const btn = [...document.querySelectorAll("button")].find(
                    (x) => x.textContent.includes("Back to Notes"),
                );
                btn?.click();
            });
            await p.waitForSelector(".layout", { timeout: 15000 });
        }
        async function openTeleport(p) {
            await p.evaluate(() => {
                document.querySelector("span.app-title")?.click();
            });
            await p.waitForSelector(".teleport-modal", { timeout: 15000 });
        }
    },
};
