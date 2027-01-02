// A mock Jev decision-model provider (TypeSafe AI "System One") for the E2E
// suite: POST /v1/systemone answered with deterministic calibrated
// distributions, so the rss reader's Jev path (docs/RSSReader.md §15) can be
// exercised end-to-end against the real server + real UI.
//
// The app dials note-sourced provider URLs through the SSRF guard; the
// runner boots the server with MENTIS_LLM_ALLOW_PRIVATE_HOSTS=1 so this
// loopback mock is reachable (same hatch as mockllm/mockmastodon).
//
// Deterministic answers (chosen so the expected-value math lands on round
// numbers — the spec asserts exact points):
//   significance  score  p{"6"}=1.0          → expected 0.8 (level value)
//   negativity    noul   0.0                  → positivity 1.0
//   relevance     score  p{"4"}=1.0          → expected 1.0
//   affected_*    choice p{"none"}=1.0       → 0 millions (humans term 0)
//   tag_<slug>    noul   0.9 when the article text contains the tag phrase
//                         (parsed from the question instructions), else 0.1
//   ping          noul   0.97                 (the inferencer test action)
// With the default formula that yields points = 10*(0.5*0.8 + 0.25*1.0 +
// 0.15*1.0 + 0.10*0) = 8.0 and confidence = min(0.8, 0.6, 0.9) = 0.6.
//
// Auth: expects "Authorization: Bearer e2e-jev-key" (401 otherwise) so the
// inferencer note's write-only key flow is proven end-to-end. Every request
// is recorded (call count, article titles, last body) for assertions.

import http from "node:http";

export const MOCK_JEV_KEY = "e2e-jev-key";
export const MOCK_JEV_MODEL_ECHO = "jev-1.16.0-e2e"; // versioned model echo

function buildAnswers(parsed) {
    const questions = parsed?.questions || {};
    const state = parsed?.state || {};
    const haystack = `${state.title || ""} ${state.content || ""}`.toLowerCase();
    const answers = {};
    for (const [id, q] of Object.entries(questions)) {
        if (id === "significance") {
            answers[id] = {
                type: "score",
                score: 6,
                legend: { 6: "very_high" },
                probabilities: { 6: 1.0 },
                confidence: 0.8,
            };
        } else if (id === "negativity") {
            answers[id] = { type: "noul", noul: 0.0 };
        } else if (id === "relevance") {
            answers[id] = {
                type: "score",
                score: 4,
                legend: { 4: "extreme" },
                probabilities: { 4: 1.0 },
                confidence: 0.6,
            };
        } else if (id.startsWith("affected_")) {
            answers[id] = {
                type: "choice",
                choice: "none",
                probabilities: { none: 1.0 },
                confidence: 0.9,
            };
        } else if (id.startsWith("tag_")) {
            // The question instructions name the vocabulary phrase:
            // 'Is this article substantially about "<phrase>"?'
            const m = /about "([^"]+)"/.exec(q?.instructions || "");
            const phrase = (m ? m[1] : id.slice(4)).toLowerCase();
            answers[id] = { type: "noul", noul: haystack.includes(phrase) ? 0.9 : 0.1 };
        } else if (id === "ping") {
            answers[id] = { type: "noul", noul: 0.97 };
        } else if (q?.type === "noul") {
            answers[id] = { type: "noul", noul: 0.5 };
        } else if (q?.type === "score") {
            answers[id] = { type: "score", score: 0, probabilities: { 0: 1.0 } };
        } else {
            answers[id] = { type: "choice", choice: "none", probabilities: { none: 1.0 } };
        }
    }
    return answers;
}

export async function startMockJev({ log = () => {} } = {}) {
    const state = { calls: 0, titles: [], lastRequest: null, lastAuth: "" };
    const server = http.createServer((req, res) => {
        const url = new URL(req.url, "http://127.0.0.1");
        if (req.method !== "POST" || url.pathname !== "/v1/systemone") {
            res.writeHead(404);
            res.end("not found");
            return;
        }
        let body = "";
        req.on("data", (c) => (body += c));
        req.on("end", () => {
            state.calls += 1;
            state.lastAuth = req.headers.authorization || "";
            let parsed = null;
            try {
                parsed = JSON.parse(body);
            } catch {
                /* answered 400 below */
            }
            state.lastRequest = parsed;
            if (parsed?.state?.title) state.titles.push(parsed.state.title);
            if ((req.headers.authorization || "") !== `Bearer ${MOCK_JEV_KEY}`) {
                res.writeHead(401, { "content-type": "application/json" });
                res.end(JSON.stringify({ error: "bad key" }));
                return;
            }
            if (!parsed) {
                res.writeHead(400, { "content-type": "application/json" });
                res.end(JSON.stringify({ error: "bad json" }));
                return;
            }
            res.writeHead(200, { "content-type": "application/json" });
            res.end(
                JSON.stringify({
                    model: MOCK_JEV_MODEL_ECHO,
                    answers: buildAnswers(parsed),
                    usage: { input_tokens: 128, output_tokens: 0 },
                }),
            );
        });
    });
    await new Promise((r) => server.listen(0, "127.0.0.1", r));
    const baseUrl = `http://127.0.0.1:${server.address().port}`;
    log(`[e2e] mock jev listening on ${baseUrl}`);
    return {
        baseUrl,
        state,
        stop() {
            server.close();
        },
    };
}
