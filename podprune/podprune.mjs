import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { spawnSync } from 'node:child_process';
import { parseArgs } from 'node:util';
const { values, positionals } = parseArgs({ allowPositionals: true, options: {
        model: { type: 'string', default: path.join(os.homedir(), '.cache/models/crisperwhisper-2-large-q8_0.gguf') },
        cli: { type: 'string', default: process.env.AUDIOCPP_CLI || (fs.existsSync(".build/audio/bin/audiocpp_cli") ? path.resolve(".build/audio/bin/audiocpp_cli") : "audiocpp_cli") },
        language: { type: 'string', default: 'en' }, out: { type: 'string' }, words: { type: 'string' },
        'min-pause': { type: 'string', default: '0.60' },
        'keep-pause': { type: 'string', default: '0.30' },
        'silence-db': { type: 'string', default: '-40' },
        backend: { type: 'string', default: 'best' }
    } });
if (positionals.length !== 1)
    throw Error('Usage: node podprune.mjs [--out NEW_DIRECTORY] [--words words.json] input');
const minPause = Number(values['min-pause']), keepPause = Number(values['keep-pause']);
const silenceDb = Number(values['silence-db']);
if (!(Number.isFinite(minPause) && minPause > keepPause && keepPause >= 0 && Number.isFinite(silenceDb) && silenceDb < 0))
    throw Error('Require min-pause > keep-pause >= 0 seconds and a negative silence-db');
const quietPeak = 32768 * 10 ** (silenceDb / 20);
const input = path.resolve(positionals[0]);
const out = path.resolve(values.out || path.parse(input).name + '.podprune');
function run(command, args, capture = false) {
    const r = spawnSync(command, args, { encoding: 'utf8', stdio: capture ? 'pipe' : 'inherit', maxBuffer: 64 * 1024 * 1024 });
    if (r.error)
        throw r.error;
    if (r.status !== 0)
        throw Error(command + ' failed ' + (r.stderr || ''));
    return r.stdout;
}
const stream = JSON.parse(run('ffprobe', ['-v', 'error', '-select_streams', 'a:0', '-show_entries', 'stream=channels,sample_rate', '-of', 'json', input], true)).streams[0];
const rate = Number(stream.sample_rate), frame = stream.channels * 2;
const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'podprune-'));
const raw = path.join(temp, 'source.pcm'), speech = path.join(temp, 'analysis.wav');
const staged = fs.mkdtempSync(path.join(path.dirname(out), '.podprune-run-'));
try {
    if (fs.existsSync(out))
        throw Error('Output directory already exists: ' + out);
    const ff = (...args) => run('ffmpeg', ['-v', 'error', '-nostdin', ...args]);
    ff('-i', input, '-map', '0:a:0', '-f', 's16le', raw);
    const duration = fs.statSync(raw).size / frame / rate;
    const wordFile = values.words || path.join(staged, 'words.json');
    if (!values.words) {
        ff('-i', input, '-map', '0:a:0', '-ar', '16000', '-ac', '1', speech);
        run(values.cli, ['--task', 'asr', '--family', 'crisperwhisper', '--backend', values.backend, '--model', values.model, '--audio', speech, '--request-option', 'language=' + values.language, '--words-out', wordFile]);
    }
    const data = JSON.parse(fs.readFileSync(wordFile, 'utf8'));
    const words = (data.words ?? data).map(w => ({
        text: w.word ?? w.text, start: w.start ?? w.start_sample / (data.sample_rate ?? 16000),
        end: w.end ?? w.end_sample / (data.sample_rate ?? 16000)
    }));
    for (const [i, w] of words.entries()) {
        if (typeof w.text !== 'string' || !(w.start >= 0 && w.end >= w.start && w.end <= duration + 0.1) || (i && w.start < words[i - 1].start))
            throw Error('Invalid timestamp at word ' + i);
        w.key = w.text.toLowerCase().replace(/[^\p{L}\p{N}]/gu, '');
    }
    const cuts = [];
    const add = (start, end, reason, text) => { if (end > start)
        cuts.push({ start, end, reason, text }); };
    const filler = values.language === 'de' ? /^(äh+|ähm+|ehm+)$/i : /^(um+|uh+|erm+)$/i;
    for (const w of words)
        if (filler.test(w.key))
            add(w.start, w.end, 'filler', w.text);
    // Inspect all channels in 10 ms blocks.
    const source = fs.openSync(raw, 'r'), blockFrames = Math.max(1, Math.round(rate / 100));
    const buffer = Buffer.alloc(blockFrames * frame * 100);
    const totalFrames = Math.round(duration * rate);
    let quietStart = 0;
    function endQuiet(at) {
        if (quietStart !== null && at - quietStart >= minPause)
            add(quietStart + keepPause / 2, at - keepPause / 2, 'pause');
        quietStart = null;
    }
    for (let base = 0; base < totalFrames;) {
        const bytes = fs.readSync(source, buffer, 0, Math.min(buffer.length, (totalFrames - base) * frame), base * frame);
        for (let off = 0; off < bytes; off += blockFrames * frame) {
            let peak = 0;
            for (let j = off; j < Math.min(bytes, off + blockFrames * frame); j += 2)
                peak = Math.max(peak, Math.abs(buffer.readInt16LE(j)));
            const at = (base + off / frame) / rate;
            if (peak > quietPeak)
                endQuiet(at);
            else
                quietStart ??= at;
        }
        base += bytes / frame;
    }
    endQuiet(duration);
    function energy(start, end) {
        let sum = 0, count = 0;
        for (let p = Math.round(start * rate) * frame, stop = Math.min(totalFrames, Math.round(end * rate)) * frame; p < stop;) {
            const n = fs.readSync(source, buffer, 0, Math.min(buffer.length, stop - p), p);
            for (let j = 0; j < n; j += 2)
                sum += buffer.readInt16LE(j) ** 2;
            count += n / 2;
            p += n;
        }
        return sum / Math.max(count, 1);
    }
    // Adjacent exact takes only. Keep the take with the greater mean-square amplitude.
    for (let i = 0; i < words.length; i++) {
        for (let len = Math.min(60, Math.floor((words.length - i) / 2)); len >= 1; len--) {
            const matches = j => j + len <= words.length && words[j].start - words[j - 1].end < 3 &&
                words.slice(i, i + len).every((w, k) => w.key && w.key === words[j + k].key);
            if (!matches(i + len))
                continue;
            if (len === 1 && !matches(i + 2)) continue;
            const takes = [i];
            for (let j = i + len; matches(j); j += len)
                takes.push(j);
            const score = j => energy(words[j].start, words[j + len - 1].end);
            const kept = takes.reduce((best, j) => score(j) > score(best) ? j : best);
            for (const j of takes)
                if (j !== kept)
                    add(words[j].start, words[j + len - 1].end, 'repeated phrase', words.slice(j, j + len).map(w => w.text).join(' '));
            i = takes.at(-1) + len - 1;
            break;
        }
    }
    cuts.sort((a, b) => a.start - b.start);
    const ranges = [];
    for (const cut of cuts) {
        const a = Math.round(cut.start * rate), b = Math.min(totalFrames, Math.round(cut.end * rate));
        const last = ranges.at(-1);
        if (last && a <= last[1])
            last[1] = Math.max(last[1], b);
        else
            ranges.push([a, b]);
    }
    fs.writeFileSync(path.join(staged, 'cuts.json'), JSON.stringify({ input, sampleRate: rate, duration, cuts, removedFrameRanges: ranges }, null, 2) + '\n');
    const edited = path.join(temp, 'edited.pcm'), dest = fs.openSync(edited, 'wx');
    const fadeFrames = Math.max(1, Math.round(rate * 0.003));
    let pos = 0;
    for (const [start, end] of [...ranges, [totalFrames, totalFrames]]) {
        const first = pos / frame;
        while (pos < start * frame) {
            const n = fs.readSync(source, buffer, 0, Math.min(buffer.length, start * frame - pos), pos);
            // Taper the two edges of each splice to avoid waveform discontinuities.
            for (let k = 0; k < n / frame; k++) {
                const index = pos / frame + k;
                const gain = Math.min(1, first > 0 ? (index - first) / fadeFrames : 1, start < totalFrames ? (start - 1 - index) / fadeFrames : 1);
                if (gain < 1)
                    for (let ch = 0; ch < stream.channels; ch++) {
                        const offset = k * frame + 2 * ch;
                        buffer.writeInt16LE(Math.round(buffer.readInt16LE(offset) * gain), offset);
                    }
            }
            let written = 0;
            while (written < n)
                written += fs.writeSync(dest, buffer, written, n - written);
            pos += n;
        }
        pos = end * frame;
    }
    fs.closeSync(dest);
    fs.closeSync(source);
    ff('-f', 's16le', '-ar', String(rate), '-ac', String(stream.channels), '-i', edited, '-rf64', 'auto', path.join(staged, 'cleaned.wav'));
    fs.renameSync(staged, out);
    console.log(out, cuts.length + ' suggested cuts');
}
finally {
    fs.rmSync(staged, { recursive: true, force: true });
    fs.rmSync(temp, { recursive: true, force: true });
}
