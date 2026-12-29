import { spawn, spawnSync } from "node:child_process";
import { existsSync } from "node:fs";

const MAX_CAPTURE_CHARS = 256 * 1024;
const MAX_FAILURE_OUTPUT_CHARS = 32 * 1024;
const FAILURE_HEAD_CHARS = 8 * 1024;
const KILL_GRACE_MS = 250;

function killProcessTree(child, signal, sync = false) {
    if (child.pid && process.platform === "win32") {
        const args = ["/pid", String(child.pid), "/T", "/F"];
        if (sync) {
            const result = spawnSync("taskkill", args, { stdio: "ignore" });
            if (result.status === 0) {
                return;
            }
        } else {
            try {
                const killer = spawn("taskkill", args, { stdio: "ignore" });
                killer.once("error", () => {
                    try {
                        child.kill(signal);
                    } catch {
                        // The process may already have exited.
                    }
                });
                return;
            } catch {
                // Fall back to the direct child below.
            }
        }
    }
    if (child.pid && process.platform !== "win32") {
        try {
            process.kill(-child.pid, signal);
            return;
        } catch {
            // Fall back to the direct child for permissions or platform errors.
        }
    }
    try {
        child.kill(signal);
    } catch {
        // The process may already have exited between the event and the kill.
    }
}

const liveChildren = new Set();
let cleanupHandlersInstalled = false;

function killLiveChildren(sync = false) {
    for (const child of liveChildren) {
        killProcessTree(child, "SIGKILL", sync);
    }
}

function installCleanupHandlers() {
    if (cleanupHandlersInstalled) {
        return;
    }
    process.on("exit", () => killLiveChildren(true));
    process.on("SIGINT", () => {
        killLiveChildren(true);
        process.exit(130);
    });
    process.on("SIGTERM", () => {
        killLiveChildren(true);
        process.exit(143);
    });
    cleanupHandlersInstalled = true;
}

function createCapture() {
    const headLimit = MAX_CAPTURE_CHARS / 2;
    const tailLimit = MAX_CAPTURE_CHARS / 2;
    let head = "";
    let tail = "";
    let total = 0;

    return {
        push(chunk) {
            const text = chunk.toString();
            total += text.length;
            if (head.length < headLimit) {
                head += text.slice(0, headLimit - head.length);
            }
            tail = text.length >= tailLimit ? text.slice(-tailLimit) : (tail + text).slice(-tailLimit);
        },
        get truncated() {
            return total > MAX_CAPTURE_CHARS;
        },
        text() {
            if (total <= MAX_CAPTURE_CHARS) {
                const overlap = Math.max(0, head.length + tail.length - total);
                return head + tail.slice(overlap);
            }
            return `${head}\n... ${total - MAX_CAPTURE_CHARS} characters elided ...\n${tail}`;
        },
    };
}

function renderOutput(text) {
    const lines = [];
    for (const line of text.split("\n")) {
        if (!line.startsWith("{")) {
            lines.push(line);
            continue;
        }
        try {
            const event = JSON.parse(line);
            if (!event || typeof event.Package !== "string" || typeof event.Action !== "string") {
                lines.push(line);
            } else if (typeof event.Output === "string") {
                lines.push(...event.Output.replace(/\n$/, "").split("\n"));
            }
        } catch {
            lines.push(line);
        }
    }
    return lines.join("\n");
}

function failure(group, started, output, outputTruncated, code, message, extra = {}) {
    return {
        name: group.name,
        ok: false,
        durationMS: performance.now() - started,
        output,
        outputTruncated,
        error: { code, message },
        ...extra,
    };
}

async function executeGroup(group, deadline, abortSignal) {
    const started = performance.now();
    const stdoutCapture = createCapture();
    const stderrCapture = createCapture();
    let output = "";
    let stdout = "";
    let stderr = "";
    let outputTruncated = false;
    let child;
    let timer;
    let killTimer;
    let onAbort;
    let timedOut = false;
    let aborted = false;

    const collectOutput = () => {
        stdout = stdoutCapture.text();
        stderr = stderrCapture.text();
        output = [renderOutput(stdout), renderOutput(stderr)].filter((text) => text.length > 0).join("\n");
        outputTruncated = stdoutCapture.truncated || stderrCapture.truncated;
    };

    try {
        if (abortSignal.aborted) {
            return failure(group, started, output, outputTruncated, "aborted", "not started after another group failed");
        }
        if (group.requiredFiles) {
            if (group.requiredFiles.length === 0) {
                return failure(group, started, output, outputTruncated, "files", "no test files configured");
            }
            const missing = group.requiredFiles.filter((path) => !existsSync(path));
            if (missing.length > 0) {
                return failure(group, started, output, outputTruncated, "files", `missing test files: ${missing.join(", ")}`);
            }
        }

        if (deadline - performance.now() <= 0) {
            return failure(group, started, output, outputTruncated, "budget", "time budget expired before the group started");
        }

        child = spawn(group.command, group.args || [], {
            cwd: group.cwd,
            env: {
                ...process.env,
                CI: "1",
                NO_COLOR: "1",
                FORCE_COLOR: "0",
                ...group.env,
            },
            detached: process.platform !== "win32",
            stdio: ["ignore", "pipe", "pipe"],
        });
        liveChildren.add(child);
        child.once("close", () => liveChildren.delete(child));
        child.stdout.setEncoding("utf8");
        child.stderr.setEncoding("utf8");
        child.stdout.on("data", (chunk) => stdoutCapture.push(chunk));
        child.stderr.on("data", (chunk) => stderrCapture.push(chunk));

        const completion = new Promise((resolve, reject) => {
            child.once("error", reject);
            child.once("close", (code, signal) => resolve({ code, signal }));
        });
        let notifyKillSettled;
        const killed = new Promise((resolve) => {
            notifyKillSettled = () => resolve({ code: null, signal: "SIGKILL", killGraceExpired: true });
        });
        const killAndBound = () => {
            killProcessTree(child, "SIGKILL");
            if (killTimer) {
                return;
            }
            killTimer = setTimeout(() => {
                child.stdout.destroy();
                child.stderr.destroy();
                notifyKillSettled();
            }, KILL_GRACE_MS);
        };
        timer = setTimeout(() => {
            timedOut = true;
            killAndBound();
        }, Math.max(1, deadline - performance.now()));
        onAbort = () => {
            aborted = true;
            if (timer) {
                clearTimeout(timer);
            }
            killAndBound();
        };
        abortSignal.addEventListener("abort", onAbort, { once: true });
        if (abortSignal.aborted) {
            onAbort();
        }

        const outcome = await Promise.race([completion, killed]);
        collectOutput();
        const { code, signal } = outcome;
        const extra = { exitCode: code, exitSignal: signal };
        if (outcome.killGraceExpired) {
            extra.outputPipesDestroyed = true;
        }
        if (timedOut) {
            const message = `exceeded the ${Math.round(deadline - started)}ms group deadline`;
            const detail = outcome.killGraceExpired ? "; output pipes remained open after SIGKILL" : "";
            return failure(group, started, output, outputTruncated, "budget", `${message}${detail}`, extra);
        }
        if (aborted) {
            const detail = outcome.killGraceExpired ? "; output pipes remained open after SIGKILL" : "";
            return failure(group, started, output, outputTruncated, "aborted", `stopped after another group failed${detail}`, extra);
        }
        if (code !== 0) {
            return failure(group, started, output, outputTruncated, "exit", `command exited with code ${code}${signal ? ` (${signal})` : ""}`, extra);
        }
        if (outputTruncated) {
            return failure(group, started, output, outputTruncated, "capture", "output exceeded the 256 KiB per-stream capture bound; refusing to validate truncated output", extra);
        }

        let details = "";
        if (group.validate) {
            try {
                details = group.validate({ output, stdout, stderr, exitCode: code }) || "";
            } catch (error) {
                return failure(group, started, output, outputTruncated, "validation", error.message, extra);
            }
        }
        return {
            name: group.name,
            ok: true,
            durationMS: performance.now() - started,
            output,
            outputTruncated,
            details: String(details),
            exitCode: code,
            exitSignal: signal,
        };
    } catch (error) {
        collectOutput();
        const code = error.code === "ENOENT" ? "spawn" : "runner";
        return failure(group, started, output, outputTruncated, code, `could not run ${group.command}: ${error.message}`);
    } finally {
        if (timer) {
            clearTimeout(timer);
        }
        if (killTimer) {
            clearTimeout(killTimer);
        }
        if (child && onAbort) {
            abortSignal.removeEventListener("abort", onAbort);
        }
    }
}

export async function runGroups(groups, options = {}) {
    const budgetMS = options.budgetMS ?? 3000;
    const concurrency = options.concurrency ?? 4;
    if (!Array.isArray(groups) || groups.length === 0) {
        throw new Error("at least one test group is required");
    }
    if (groups.some((group) => !group || typeof group.name !== "string" || typeof group.command !== "string")) {
        throw new Error("each test group requires a name and command");
    }
    if (!Number.isFinite(budgetMS) || budgetMS <= 0) {
        throw new Error("budgetMS must be a positive number");
    }
    if (!Number.isInteger(concurrency) || concurrency < 1) {
        throw new Error("concurrency must be a positive integer");
    }

    const started = performance.now();
    const deadline = started + budgetMS;
    const controller = new AbortController();
    installCleanupHandlers();
    const results = new Array(groups.length);
    let nextIndex = 0;
    let stopped = false;

    const worker = async () => {
        while (!stopped) {
            const index = nextIndex++;
            if (index >= groups.length) {
                return;
            }
            const result = await executeGroup(groups[index], deadline, controller.signal);
            results[index] = result;
            if (!result.ok && !stopped) {
                stopped = true;
                controller.abort();
            }
        }
    };

    const workerCount = Math.min(concurrency, groups.length);
    await Promise.all(Array.from({ length: workerCount }, worker));

    for (let index = 0; index < groups.length; index++) {
        if (!results[index]) {
            results[index] = failure(groups[index], performance.now(), "", false, "not-run", "not run because another group failed");
        }
    }

    const elapsedMS = performance.now() - started;
    const budgetExceeded = elapsedMS >= budgetMS || results.some((result) => result.error?.code === "budget");
    return {
        results,
        elapsedMS,
        budgetMS,
        budgetExceeded,
        ok: !stopped && !budgetExceeded && results.every((result) => result.ok),
    };
}

export function formatSummary(summary) {
    const lines = [];
    for (const result of summary.results) {
        const seconds = (result.durationMS / 1000).toFixed(2);
        const details = result.ok && result.details ? `, ${result.details}` : "";
        lines.push(`[standard] ${result.ok ? "PASS" : "FAIL"} ${result.name} (${seconds}s${details})`);
        if (result.ok) {
            continue;
        }
        lines.push(`[standard]   ${result.error.message}`);
        if (result.output) {
            let output = result.output;
            let truncated = result.outputTruncated;
            if (output.length > MAX_FAILURE_OUTPUT_CHARS) {
                const tailChars = MAX_FAILURE_OUTPUT_CHARS - FAILURE_HEAD_CHARS;
                output = `${output.slice(0, FAILURE_HEAD_CHARS)}\n... output elided ...\n${output.slice(-tailChars)}`;
                truncated = false;
            }
            lines.push(`[standard]   output from ${result.name}:`);
            lines.push(output.replace(/^/gm, "[standard]   | "));
            if (truncated) {
                lines.push("[standard]   | ... output truncated ...");
            }
        }
    }

    const passed = summary.results.filter((result) => result.ok).length;
    const seconds = (summary.elapsedMS / 1000).toFixed(2);
    const budget = summary.budgetMS / 1000;
    lines.push(`[standard] ${passed}/${summary.results.length} groups passed in ${seconds}s (budget: below ${budget}s)`);
    if (summary.budgetExceeded) {
        lines.push("[standard] time budget exceeded");
    }
    return lines.join("\n");
}
