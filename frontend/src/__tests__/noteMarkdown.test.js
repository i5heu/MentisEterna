import { jest } from "@jest/globals";
import {
    postProcessMediaTags,
    renderMarkdown,
    renderEditorPreview,
} from "../views/noteMarkdown.js";

describe("noteMarkdown", () => {
    describe("postProcessMediaTags", () => {
        it("returns html unchanged when there are no attachments", () => {
            const html = '<p><img src="/file/1/a.mp4"></p>';
            expect(postProcessMediaTags(html, [])).toBe(html);
            expect(postProcessMediaTags(html, null)).toBe(html);
            expect(postProcessMediaTags("", [{ url: "x" }])).toBe("");
        });

        it("converts video attachments to <video> tags", () => {
            const html = '<p><img src="/file/1/a.mp4" alt="x"></p>';
            const out = postProcessMediaTags(html, [
                { url: "/file/1/a.mp4", is_video: true, is_audio: false },
            ]);
            expect(out).toContain("<video");
            expect(out).toContain('src="/file/1/a.mp4"');
            expect(out).not.toContain("<img");
        });

        it("converts audio attachments to <audio> tags", () => {
            const html = '<p><img src="/file/2/b.mp3"></p>';
            const out = postProcessMediaTags(html, [
                { url: "/file/2/b.mp3", is_audio: true },
            ]);
            expect(out).toContain("<audio");
            expect(out).not.toContain("<img");
        });

        it("leaves unknown and non-file srcs alone", () => {
            const html =
                '<p><img src="/file/9/unknown.mp4"><img src="https://x/y.png"></p>';
            const out = postProcessMediaTags(html, [
                { url: "/file/1/a.mp4", is_video: true },
            ]);
            expect(out).toBe(html);
        });
    });

    describe("renderMarkdown", () => {
        it("returns the empty hint for empty bodies", () => {
            expect(renderMarkdown("", [])).toContain("Empty");
            expect(renderMarkdown(null)).toContain("Empty");
        });

        it("renders markdown to html and swaps media tags", () => {
            const out = renderMarkdown(
                "**bold** ![](file-placeholder)",
                [],
            );
            expect(out).toContain("<strong>bold</strong>");
        });
    });

    describe("renderEditorPreview", () => {
        it("returns the preview hint for empty bodies", () => {
            expect(renderEditorPreview("", [])).toContain("Nothing to preview");
        });

        it("renders the body", () => {
            expect(renderEditorPreview("# T", [])).toContain("<h1>T</h1>");
        });
    });
});
