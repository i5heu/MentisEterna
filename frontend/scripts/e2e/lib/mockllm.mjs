// OpenAI-compatible mock LLM backend for E2E runs (wire shapes pinned from
// internal/llm/ollama.go — see the AGENTS.md "Browser E2E" section).
//
//   POST /v1/embeddings        {"model","input":"<string>"}  → {"data":[{"embedding":[2560]}]}
//   POST /v1/chat/completions  {"model","messages",...}      → single JSON, stream always false
//   GET  /v1/models                                          → {"data":[{"id","name"}]}
//   POST /backend/shutdown    (idle-stop probe; 200, ignored)
//
// Deterministic embeddings: every word hashes into the 2560-dim space, so
// texts sharing rare words land near each other — related-notes and vector
// search produce sensible neighbors in tests.
//
// Chat completions are sniffed per usage so each parser succeeds:
//   rss_summarize → {"content":{"What has changed in reality?":["F: …"],…}}
//   rss_classify  → camelCase significance/negativity/… JSON
//   title         → raw short kebab string
//   tags          → {"existing_tags":[…],"new_tags":[…]}
//   subtasks      → {"subtasks":[{"label":…}]}
//   archive chat  → prose citing [1]
//   inferencer test → "OK"

import http from "node:http";

const DIM = 2560;

// --- deterministic embeddings -------------------------------------------------
function hashWord(w) {
    let h = 5381;
    for (let i = 0; i < w.length; i++) {
        h = ((h << 5) + h + w.charCodeAt(i)) | 0;
    }
    return Math.abs(h);
}

function embedText(text) {
    const v = new Array(DIM).fill(0);
    const words = String(text)
        .toLowerCase()
        .split(/[^a-z0-9äöüß]+/)
        .filter(Boolean);
    for (const w of words) {
        const h = hashWord(w);
        const idx = h % DIM;
        const sign = (h >>> 16) % 2 === 0 ? 1 : -1;
        v[idx] += sign * (1 + (h % 7) / 10);
    }
    let norm = Math.sqrt(v.reduce((s, x) => s + x * x, 0));
    if (norm === 0) {
        v[0] = 1;
        norm = 1;
    }
    return v.map((x) => x / norm);
}

// --- canned completions -------------------------------------------------------
function classifyJSON(n) {
    // Exact camelCase keys from pkg/notetype/rss/classify.go Classification.
    return JSON.stringify({
        evaluationReflectionParagraph: `Mock reflection ${n}: relevant to distributed systems and EU cloud interests.`,
        significance: 0.7,
        negativity: 0.2,
        personalRelevance: 0.8,
        alreadyDirectlyAffectedHumansInMillions: 0.1,
        alreadyIndirectlyAffectedHumansInMillions: 0.0,
        potentialFutureDirectlyAffectedHumansInMillions: 0.5,
        potentialFutureIndirectlyAffectedHumansInMillions: 2.0,
        tags: ["mock-feed", "cloud"],
    });
}

function summarizeJSON(n, articleTitle) {
    // {"title": headline, "content": {question: [lines]}} — parsed by
    // parseSummary (fuzzy keys). The headline embeds the original article
    // title so card-title lookups keep matching after the headline swap.
    return JSON.stringify({
        title: articleTitle
            ? `Mock factual headline ${n}: ${articleTitle}`
            : `Mock factual headline ${n}`,
        content: {
            "What has changed in reality?": [`F: Mock fact ${n} — the feed item described a concrete change`],
            "Why has reality changed?": [`O: Mock observation ${n} — economic driver — commission press release`],
            "What are the new implications?": [`Q: Mock quote ${n} — "what does this mean for EU operators?" — E2E study`],
        },
    });
}

function pickCompletion(messages) {
    const text = messages.map((m) => `${m.role}: ${m.content}`).join("\n");
    const lower = text.toLowerCase();
    if (lower.includes("reply with the single word")) return "OK"; // inferencer test
    if (lower.includes("whathaschanged") || lower.includes("what has changed in reality")) {
        const titleMatch = text.match(/Article title: (.+)/);
        return summarizeJSON(++counter.summarize, titleMatch ? titleMatch[1].trim() : "");
    }
    if (lower.includes("significance")) return classifyJSON(++counter.classify);
    if (lower.includes("subtask")) {
        return JSON.stringify({
            subtasks: [
                { label: `Mock subtask alpha ${counter.subtasks + 1}`, description: "first" },
                { label: `Mock subtask beta ${counter.subtasks + 2}`, description: "second" },
                { label: `Mock subtask gamma ${counter.subtasks + 3}`, description: "third" },
            ],
        });
    }
    if (lower.includes("new_tags") || lower.includes("existing_tags")) {
        return JSON.stringify({ existing_tags: ["mock-tag-alpha"], new_tags: ["mock-tag-beta"] });
    }
    if (lower.includes("title")) return `mock-title-${++counter.title}`;
    if (lower.includes("cite") || lower.includes("citation")) {
        return `This is stated in your notes [1]. Mock verified answer ${++counter.chat}.`;
    }
    return `Mock completion ${++counter.other}.`;
}

const counter = {
    classify: 0,
    summarize: 0,
    title: 0,
    subtasks: 0,
    chat: 0,
    other: 0,
};

// --- server ------------------------------------------------------------------
export async function startMockLLM({ log = () => {} } = {}) {
    const calls = { embeddings: 0, chat: 0, models: 0, shutdown: 0 };
    const lastChatPrompt = { value: "" };

    const server = http.createServer((req, res) => {
        let body = "";
        req.on("data", (d) => {
            body += d;
        });
        req.on("end", () => {
            const path = req.url.replace(/^\/v1/, "");
            const json = () => {
                try {
                    return JSON.parse(body);
                } catch {
                    return {};
                }
            };

            if (req.method === "POST" && path === "/embeddings") {
                calls.embeddings += 1;
                const { model, input } = json();
                res.writeHead(200, { "content-type": "application/json" });
                res.end(
                    JSON.stringify({
                        object: "list",
                        model: model || "mock-embed",
                        data: [{ object: "embedding", index: 0, embedding: embedText(input ?? "") }],
                        usage: { prompt_tokens: 1, total_tokens: 1 },
                    }),
                );
                return;
            }

            if (req.method === "POST" && path === "/chat/completions") {
                calls.chat += 1;
                const { model, messages, stream } = json();
                lastChatPrompt.value = (messages || []).map((m) => m.content).join("\n").slice(0, 500);
                const content = pickCompletion(messages || []);

                if (stream) {
                    // The archive chat streams its completion (SSE): emit a
                    // reasoning frame first (shown as the model's thinking),
                    // then the answer word by word, then usage + [DONE].
                    res.writeHead(200, { "content-type": "text/event-stream" });
                    const send = (obj) => res.write(`data: ${JSON.stringify(obj)}\n\n`);
                    send({ choices: [{ delta: { reasoning_content: "Mock thinking: let me check the notes. " } }] });
                    const words = content.split(" ");
                    for (const word of words) {
                        send({ choices: [{ delta: { content: word + " " } }] });
                    }
                    send({ choices: [], usage: { prompt_tokens: 10, completion_tokens: 10, total_tokens: 20 } });
                    res.write("data: [DONE]\n\n");
                    res.end();
                    return;
                }

                res.writeHead(200, { "content-type": "application/json" });
                res.end(
                    JSON.stringify({
                        id: "mock",
                        object: "chat.completion",
                        model: model || "mock-chat",
                        choices: [{ index: 0, message: { role: "assistant", content }, finish_reason: "stop" }],
                        usage: { prompt_tokens: 10, completion_tokens: 10, total_tokens: 20 },
                    }),
                );
                return;
            }

            if (req.method === "GET" && path === "/models") {
                calls.models += 1;
                res.writeHead(200, { "content-type": "application/json" });
                res.end(
                    JSON.stringify({
                        object: "list",
                        data: [
                            { id: "mock-big", name: "mock-big" },
                            { id: "mock-middle", name: "mock-middle" },
                            { id: "mock-small", name: "mock-small" },
                            { id: "mock-tiny", name: "mock-tiny" },
                        ],
                    }),
                );
                return;
            }

            if (req.method === "POST" && path === "/backend/shutdown") {
                // LocalAI idle-stop probe (disabled via config for speed, but
                // answer 200 just in case so no error is logged).
                calls.shutdown += 1;
                res.writeHead(200, { "content-type": "application/json" });
                res.end("{}");
                return;
            }

            res.writeHead(404, { "content-type": "application/json" });
            res.end(JSON.stringify({ error: { message: `mock llm: no route ${req.method} ${req.url}` } }));
        });
    });

    await new Promise((r) => server.listen(0, "127.0.0.1", r));
    const port = server.address().port;
    const baseUrl = `http://127.0.0.1:${port}`;
    log(`[e2e] mock llm listening on ${baseUrl}`);
    return {
        baseUrl,
        calls,
        lastChatPrompt,
        stop() {
            server.close();
        },
    };
}
