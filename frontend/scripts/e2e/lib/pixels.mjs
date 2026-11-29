// Minimal PNG decoder + screenshot brightness stats — the "look at the
// screenshot" check for a dark-theme-only app.
//
// The app is dark-mode-only by design (AGENTS.md: near-black surfaces, teal
// accents). A screenshot that is largely bright/mid-gray therefore means a
// component fell back to a light background (the classic `--bg-color`-style
// bug the theme guide warns about) or a panel rendered blank-white.
//
// Decodes exactly what CDP produces: 8-bit RGBA, non-interlaced PNG
// (puppeteer's default screenshot format), using node:zlib — no deps.

import zlib from "node:zlib";

// Decode an 8-bit RGBA (color type 6) or RGB (type 2) non-interlaced PNG into
// { width, height, data } where data is a Uint8Array of RGBA pixels.
export function decodePng(buf) {
    if (buf.readUInt32BE(0) !== 0x89504e47) throw new Error("not a PNG");
    let pos = 8;
    let width = 0;
    let height = 0;
    let bitDepth = 0;
    let colorType = 0;
    let interlace = 0;
    const idat = [];
    while (pos < buf.length) {
        const len = buf.readUInt32BE(pos);
        const type = buf.toString("ascii", pos + 4, pos + 8);
        const data = buf.subarray(pos + 8, pos + 8 + len);
        if (type === "IHDR") {
            width = data.readUInt32BE(0);
            height = data.readUInt32BE(4);
            bitDepth = data[8];
            colorType = data[9];
            interlace = data[12];
        } else if (type === "IDAT") {
            idat.push(data);
        } else if (type === "IEND") {
            break;
        }
        pos += 12 + len;
    }
    if (bitDepth !== 8 || interlace !== 0 || (colorType !== 6 && colorType !== 2)) {
        throw new Error(`unsupported PNG (depth=${bitDepth} color=${colorType} interlace=${interlace})`);
    }
    const channels = colorType === 6 ? 4 : 3;
    const bpp = channels;
    const raw = zlib.inflateSync(Buffer.concat(idat));
    const stride = width * bpp;
    const out = new Uint8Array(width * height * 4);
    let prev = new Uint8Array(stride);
    for (let y = 0; y < height; y++) {
        const filter = raw[y * (stride + 1)];
        const line = raw.subarray(y * (stride + 1) + 1, (y + 1) * (stride + 1));
        if (filter === 1) {
            for (let x = bpp; x < stride; x++) line[x] = (line[x] + line[x - bpp]) & 0xff;
        } else if (filter === 2) {
            for (let x = 0; x < stride; x++) line[x] = (line[x] + prev[x]) & 0xff;
        } else if (filter === 3) {
            for (let x = 0; x < stride; x++) {
                const a = x >= bpp ? line[x - bpp] : 0;
                line[x] = (line[x] + ((a + prev[x]) >> 1)) & 0xff;
            }
        } else if (filter === 4) {
            for (let x = 0; x < stride; x++) {
                const a = x >= bpp ? line[x - bpp] : 0;
                const b = prev[x];
                const c = x >= bpp ? prev[x - bpp] : 0;
                const p = a + b - c;
                const pa = Math.abs(p - a);
                const pb = Math.abs(p - b);
                const pc = Math.abs(p - c);
                const pred = pa <= pb && pa <= pc ? a : pb <= pc ? b : c;
                line[x] = (line[x] + pred) & 0xff;
            }
        }
        for (let x = 0; x < width; x++) {
            const o = (y * width + x) * 4;
            out[o] = line[x * bpp];
            out[o + 1] = line[x * bpp + 1];
            out[o + 2] = line[x * bpp + 2];
            out[o + 3] = channels === 4 ? line[x * bpp + 3] : 255;
        }
        prev = line;
    }
    return { width, height, data: out };
}

// Luminance histogram of a decoded screenshot.
//
// bright  > 200: near-white pixels (white panels, light fallbacks)
// mid     61..200: gray/bright-accent bulk — a light-gray panel shows here
// dark    <= 60: the intended near-black surfaces
export function brightnessStats(png) {
    const { width, height, data } = png;
    let bright = 0;
    let mid = 0;
    let dark = 0;
    let sum = 0;
    const n = width * height;
    for (let i = 0; i < n; i++) {
        const o = i * 4;
        const lum = 0.2126 * data[o] + 0.7152 * data[o + 1] + 0.0722 * data[o + 2];
        sum += lum;
        if (lum > 200) bright++;
        else if (lum > 60) mid++;
        else dark++;
    }
    return {
        width,
        height,
        avgLum: Math.round((sum / n) * 10) / 10,
        brightPct: pct(bright, n),
        midPct: pct(mid, n),
        darkPct: pct(dark, n),
    };
}

export function pct(part, total) {
    return Math.round((part / total) * 10000) / 100;
}

// Assert a screenshot of the dark-only app is actually dark and not blank.
// Thresholds are generous: teal-on-dark text and amber accents sit in `mid`,
// but must stay a small fraction; a white/light panel would blow past these.
export function assertDarkTheme(png, { label, maxBrightPct = 5, maxMidPct = 30 } = {}) {
    const s = brightnessStats(png);
    if (s.brightPct > maxBrightPct) {
        throw new Error(
            `${label}: screenshot is ${s.brightPct}% near-white pixels (avg lum ${s.avgLum}) — ` +
                `a light-background fallback leaked into the dark theme`,
        );
    }
    if (s.midPct > maxMidPct) {
        throw new Error(
            `${label}: screenshot is ${s.midPct}% mid-bright pixels (avg lum ${s.avgLum}) — ` +
                `suspected large light-gray area`,
        );
    }
    if (s.darkPct < 50) {
        throw new Error(
            `${label}: only ${s.darkPct}% dark pixels (avg lum ${s.avgLum}) — screen looks blank/wrong`,
        );
    }
    return s;
}
