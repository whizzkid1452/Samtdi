const columnCount = 480;
// Bound the RIFF metadata we retain while looking for the PCM data chunk.
const headerLimit = 1024 * 1024;

function tag(bytes, offset) {
    return String.fromCharCode(...bytes.subarray(offset, offset + 4));
}

function readLayout(bytes) {
    if (bytes.length < 12) return;
    if (tag(bytes, 0) !== "RIFF" || tag(bytes, 8) !== "WAVE") throw new Error("invalid_wav");

    const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    let frameBytes;
    for (let offset = 12; offset + 8 <= bytes.length;) {
        const name = tag(bytes, offset);
        const size = view.getUint32(offset + 4, true);
        const data = offset + 8;
        if (name === "data") {
            if (!frameBytes || !size || size % frameBytes) throw new Error("invalid_wav_frames");
            return { firstFrame: data, frameBytes, frames: size / frameBytes };
        }
        if (data + size > headerLimit) throw new Error("unsupported_wav_header");
        if (data + size > bytes.length) return;

        if (name === "fmt ") {
            if (size < 16) throw new Error("invalid_wav_format");
            const format = view.getUint16(data, true);
            const channels = view.getUint16(data + 2, true);
            const alignment = view.getUint16(data + 12, true);
            const bits = view.getUint16(data + 14, true);
            if (format !== 1 || bits !== 16 || channels < 1 || channels > 2 || alignment !== channels * 2)
                throw new Error("unsupported_wav_format");
            frameBytes = alignment;
        }
        offset = data + size + (size % 2);
    }
}

function append(left, right) {
    if (!left.length) return right;

    const bytes = new Uint8Array(left.length + right.length);
    bytes.set(left);
    bytes.set(right, left.length);
    return bytes;
}

export async function readWavPeaks(url, signal) {
    const response = await fetch(url, { signal });
    if (!response.ok || !response.body) throw new Error("wav_unavailable");

    const reader = response.body.getReader();
    const low = new Float32Array(columnCount);
    const high = new Float32Array(columnCount);
    let remaining = new Uint8Array();
    let layout;
    let frame = 0;
    try {
        while (!layout || frame < layout.frames) {
            const { done, value } = await reader.read();
            if (done) throw new Error("incomplete_wav");

            remaining = append(remaining, value);
            if (!layout) {
                layout = readLayout(remaining);
                if (!layout) {
                    if (remaining.length >= headerLimit) throw new Error("unsupported_wav_header");
                    continue;
                }
                remaining = remaining.subarray(layout.firstFrame);
            }

            const view = new DataView(remaining.buffer, remaining.byteOffset, remaining.byteLength);
            let offset = 0;
            while (offset + layout.frameBytes <= remaining.length && frame < layout.frames) {
                const column = Math.floor(frame * columnCount / layout.frames);
                for (let channel = 0; channel < layout.frameBytes; channel += 2) {
                    const sample = view.getInt16(offset + channel, true) / 32768;
                    low[column] = Math.min(low[column], sample);
                    high[column] = Math.max(high[column], sample);
                }
                frame += 1;
                offset += layout.frameBytes;
            }
            remaining = remaining.slice(offset, offset + layout.frameBytes - 1);
        }
        return { low, high };
    } finally {
        // Stop reading any trailing chunks once the declared PCM data has been processed.
        await reader.cancel().catch(() => {});
        reader.releaseLock();
    }
}

export function drawWaveform(canvas, peaks, progress, active) {
    const context = canvas.getContext("2d");
    if (!context) return;

    const { width, height } = canvas;
    const middle = height / 2;
    context.clearRect(0, 0, width, height);
    context.fillStyle = getComputedStyle(canvas).color;
    context.globalAlpha = active ? 1 : 0.65;
    if (peaks) {
        const step = width / peaks.high.length;
        for (let column = 0; column < peaks.high.length; column += 1) {
            const top = middle - peaks.high[column] * (middle - 2);
            const bottom = middle - peaks.low[column] * (middle - 2);
            context.fillRect(column * step, top, step, Math.max(1, bottom - top));
        }
    } else {
        context.fillRect(0, middle, width, 1);
    }

    if (progress > 0 || active) context.fillRect(Math.min(width - 1, progress * width), 0, 1, height);
    context.globalAlpha = 1;
}
