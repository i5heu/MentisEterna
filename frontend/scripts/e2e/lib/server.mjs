// Boots the real MentisEterna Go server against a throwaway SQLite DB.
// Shared by e2e-verify.mjs and the feature suite (scripts/e2e-run.mjs).
//
// Snap-Chromium note: the browser profile must live under $HOME, but the
// server binary/DB live in os.tmpdir() — only Chromium is snap-confined.

import { execFileSync, spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

export async function bootServer({ serverDir, env = {}, configExtra = "", log = () => {} } = {}) {
    const buildDir = fs.mkdtempSync(path.join(os.tmpdir(), "mentis-e2e-"));
    const binPath = path.join(buildDir, "mentis-server");
    log("[e2e] building server binary...");
    execFileSync("go", ["build", "-o", binPath, "./cmd/server"], { cwd: serverDir, stdio: "inherit" });

    const port = 18000 + Math.floor(Math.random() * 2000);
    const dbPath = path.join(buildDir, "e2e.db");
    const configPath = path.join(buildDir, "config.toml");
    fs.writeFileSync(
        configPath,
        // The harness serves 127.0.0.1, but go-webauthn v0.18+ requires a
        // domain-string RP ID (an IP literal is refused): pin one so the
        // server boots with passkeys ENABLED — the same shape the suite
        // tested before the upgrade. Chromium still refuses the ceremonies
        // client-side (RP ID "localhost" is not registrable to the
        // 127.0.0.1 origin), so the auth spec's inline-rejection behavior
        // is unchanged.
        //
        // public_base_url is set explicitly because the mastodon OAuth
        // hardening derives the redirect base from it and refuses
        // start_oauth when it is unset. Loopback http is accepted
        // (cookies stay non-Secure, trusted-host enforcement stays off),
        // the explicit webauthn_rpid pin above still wins for the RP ID,
        // and PublicBaseURL has no other consumer than the mastodon
        // OAuth code — so this cannot change any other spec's behavior.
        `[database]\npath = "${dbPath}"\n\n[server]\naddr = "127.0.0.1:${port}"\npublic_base_url = "http://127.0.0.1:${port}"\n\n[auth]\nwebauthn_rpid = "localhost"\n${configExtra}`,
    );

    // Since the auth hardening (64cbac4) the initial admin password comes
    // from MENTIS_INITIAL_PASSWORD (min 12 chars) and is never printed —
    // the harness sets a fixed one instead of parsing it from stdout.
    const adminPassword = "e2e-test-password-123";
    const server = spawn(binPath, ["-config", configPath, "-create-db"], {
        cwd: serverDir,
        env: { ...process.env, MENTIS_INITIAL_PASSWORD: adminPassword, ...env },
    });

    let serverLog = "";
    server.stdout.on("data", (d) => {
        serverLog += d.toString();
    });
    server.stderr.on("data", (d) => {
        serverLog += d.toString();
    });

    async function waitHealthy() {
        for (let i = 0; i < 100; i++) {
            if (adminPassword) {
                try {
                    const r = await fetch(`http://127.0.0.1:${port}/health`);
                    if (r.ok) return;
                } catch {
                    /* not up yet */
                }
            }
            await new Promise((r) => setTimeout(r, 150));
        }
        throw new Error("server did not become healthy\n" + serverLog.slice(-2000));
    }
    await waitHealthy();

    let stopped = false;
    return {
        baseUrl: `http://127.0.0.1:${port}`,
        port,
        dbPath,
        adminPassword,
        getLog: () => serverLog,
        async stop() {
            if (stopped) return;
            stopped = true;
            server.kill("SIGTERM");
            await new Promise((r) => setTimeout(r, 300));
            fs.rmSync(buildDir, { recursive: true, force: true });
        },
    };
}
