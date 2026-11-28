import MarkdownIt from "markdown-it";
import markdownItFootnote from "markdown-it-footnote";
import spoilerPlugin from "../spoilerPlugin.js";

// Shared markdown renderer for the notes view (body preview, child/thread
// message bodies). One instance for the whole view.
const md = new MarkdownIt({ html: false, linkify: true, breaks: true }).use(
    markdownItFootnote,
).use(spoilerPlugin);

// Post-process rendered HTML: convert <img> tags to <video>/<audio> for media files.
export function postProcessMediaTags(html, attachments) {
    if (!html || !attachments?.length) return html;
    const mediaFiles = new Map();
    for (const f of attachments) {
        if ((f.is_video || f.is_audio) && f.url) {
            mediaFiles.set(f.url, f);
        }
    }
    if (mediaFiles.size === 0) return html;
    // Replace <img src="/file/X/Y" ...> with <video> or <audio> for known media files
    return html.replace(
        /<img\b[^>]*\bsrc="([^"]*\/file\/[^"]+)"[^>]*>/gi,
        (match, src) => {
            const file = mediaFiles.get(src);
            if (!file) return match;
            if (file.is_audio) {
                return `<audio src="${src}" controls class="inline-audio" preload="metadata"></audio>`;
            }
            return `<video src="${src}" controls class="inline-video" preload="metadata"></video>`;
        },
    );
}

// Render any markdown body (used for child/thread messages and the editor preview).
export function renderMarkdown(body, attachments) {
    if (!body) {
        return '<p style="color: var(--font-color-secondary);">Empty</p>';
    }
    return postProcessMediaTags(md.render(body), attachments);
}

// The editor preview for the currently selected note.
export function renderEditorPreview(body, attachments) {
    if (!body) {
        return '<p style="color: var(--font-color-secondary);">Nothing to preview</p>';
    }
    return postProcessMediaTags(md.render(body), attachments);
}
