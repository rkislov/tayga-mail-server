#!/usr/bin/python3 -I
# SPDX-License-Identifier: Apache-2.0
"""Offline, single-room streaming worker. No microphone, network or file output."""
import hashlib
import importlib.util
import json
import os
import struct
import sys
import time
import unicodedata
from collections import deque
from concurrent.futures import ThreadPoolExecutor
from functools import lru_cache
from pathlib import Path

import ctranslate2
import sentencepiece

LANGUAGES = ("ru", "en", "zh", "ar")
def clean(text):
    return " ".join("".join(ch if unicodedata.category(ch) not in ("Cc", "Cf")
                            else " " for ch in text).split())[-320:]


def compute_type():
    # Allow a wrapper to select FP32 on older x86 hosts where the default
    # quantized kernels are much slower. Other hosts retain the model default.
    mode = os.getenv("TAYGA_CAPTION_COMPUTE_TYPE", "default")
    if mode not in ("default", "float32"):
        raise ValueError("invalid caption compute type")
    return mode


class Pair:
    def __init__(self, base, src, dst):
        root = base / (src + "_" + dst)
        data = json.loads((root / "metadata.json").read_text(encoding="utf-8"))
        if data.get("from_code") != src or data.get("to_code") != dst:
            raise ValueError("wrong language pair")
        self.sp = sentencepiece.SentencePieceProcessor(
            model_file=str(root / "sentencepiece.model"))
        mode = compute_type()
        self.model = ctranslate2.Translator(str(root / "model"), device="cpu",
                                           inter_threads=1, intra_threads=1, compute_type=mode)
        if mode == "float32":
            # Initialize math kernels before signalling readiness. Discard output.
            self.translate(".", False)

    def translate(self, text, final):
        tokens = self.sp.encode(text, out_type=str)[-160:]
        if not tokens:
            return ""
        result = self.model.translate_batch([tokens], beam_size=2 if final else 1, max_decoding_length=128,
                                            no_repeat_ngram_size=4)[0]
        return clean(self.sp.decode(result.hypotheses[0]).replace("▁", " "))


class Translator:
    def __init__(self, model_dir, source):
        self.source = source
        self.to_en = Pair(model_dir, source, "en") if source != "en" else None
        self.from_en = {lang: Pair(model_dir, "en", lang) for lang in LANGUAGES
                        if lang not in ("en", source)}

    def lines(self, original, mask, final):
        wanted = [lang for i, lang in enumerate(LANGUAGES) if mask & (1 << i)]
        en = original
        if self.to_en and any(lang != self.source for lang in wanted):
            en = self.to_en.translate(original, final)
        return {lang: (original if lang == self.source else en if lang == "en"
                       else self.from_en[lang].translate(en, final)) for lang in wanted}


class LiveTranslation:
    """One bounded translation queue per room, separate from PCM ingestion."""

    def __init__(self, translator, executor):
        self.translator = translator
        self.executor = executor
        self.original = 1 << LANGUAGES.index(translator.source)
        self.pending = deque()
        self.active = None
        self.previous = ("", 0)

    def discontinuity(self):
        # An interim translation from the lost context must not resurface
        # after the gap. Already accepted finals still belong to the meeting.
        self.previous = ("", 0)
        self.pending = deque(job for job in self.pending if job[2])
        if self.active and not self.final:
            self.allowed = 0
            if self.active.cancel():
                self.active = None

    def advance(self, text, mask, final, start=None):
        # The SFU expects exactly one response to every 100 ms of sound.
        # Return the original as soon as possible. Completed translations
        # are collected on subsequent ticks, including during silence.
        lines = {}
        update = text and (final or self.previous != (text, mask))
        self.previous = ("", 0) if final else (text, mask)
        if update and mask & self.original:
            lines[self.translator.source] = text
        targets = mask & ~self.original

        # A listener can leave or switch languages while a job is running.
        # Remove cancelled outputs even if a language is re-enabled later.
        if self.active:
            self.allowed &= targets
        if self.pending:
            self.pending = deque((value, langs & targets, done, stamp)
                                 for value, langs, done, stamp in self.pending if langs & targets)
        if update and targets:
            # There is no value in queuing every revision of the same words.
            # Keep each final in order, even if two utterances are identical.
            if self.pending and not self.pending[-1][2]:
                self.pending.pop()
            if len(self.pending) >= 4:
                raise RuntimeError("translation backlog exceeded")
            self.pending.append((text, targets, final, start))

        if self.active:
            # Do not tag an interim translation as final (or the reverse).
            # If their flags differ, the translation goes on the next tick.
            if self.active.done() and (not lines or (self.final == final and self.stamp == start)):
                translated = self.active.result()
                for i, lang in enumerate(LANGUAGES):
                    if self.allowed & (1 << i) and translated.get(lang):
                        lines[lang] = translated[lang]
                        final, start = self.final, self.stamp
                self.active = None
            elif time.monotonic() - self.started > 5:
                raise TimeoutError("translation unavailable")
        if not self.active and self.pending:
            value, self.allowed, self.final, self.stamp = self.pending.popleft()
            self.started = time.monotonic()
            self.active = self.executor.submit(self.translator.lines, value, self.allowed, self.final)
        return ({"lines": lines, "final": bool(final), **({"ms": start} if start is not None else {})}
                if lines else {})


# The pinned file is Gomon by Anton Palgunov (AGPL-3.0-or-later). Use its
# streaming implementation unchanged, without its HTTP poller or room join.
def load(root):
    worker = root / 'live_worker.py'
    if hashlib.sha256(worker.read_bytes()).hexdigest() != '458f09fec3c4b30000cc0d01019e1e1c215ca5a3da6452596b05bb38e086c0e3':
        raise ValueError('Gomon speech worker mismatch')
    if not (root / 'silero_vad.onnx').is_file():
        raise ValueError('missing voice activity model')
    spec = importlib.util.spec_from_file_location('gomon_live', worker)
    module = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    settings = module.Settings(gigaam_dir=str(root), stt_models_dir=str(root), threads=1, pause_ms=480)
    models = module.Models(settings)
    models.voice = None
    path = root / 'speaker_models.py'
    if path.exists():
        if hashlib.sha256(path.read_bytes()).hexdigest() != 'b743447a356f94060c836f242181861e8119d1b32a2513d9e53dd93de9c9c0f9':
            raise ValueError('Gomon speaker model loader mismatch')
        spec = importlib.util.spec_from_file_location('gomon_speakers', path)
        diar = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(diar)
        models.voice = diar.CamPP(str(root), threads=1)
    return module, settings, models


def voice(models, data, start, end):
    # Anonymous, per-microphone grouping. Never enroll or persist a voice.
    if models.voice is None or end - start < 1000:
        return None
    return models.voice(data[max(0, start * 16):end * 16]).tolist()


@lru_cache(maxsize=1)
def resample_window():
    # The default scipy 3:1 polyphase filter, constant across all 48 kHz packets.
    import numpy as np
    from scipy.signal import firwin
    return firwin(61, 1/3, window=('kaiser', 5.0)).astype(np.float32)


def samples(pcm):
    import numpy as np
    from scipy.signal import resample_poly
    return resample_poly(np.frombuffer(pcm, dtype='<i2').astype(np.float32) / 32768, 1, 3, window=resample_window())


def archive(module, settings, models):
    # The streaming decoder may keep the last word open across several
    # seconds of silence. Use Gomon's speech boundaries as the outer bounds,
    # retaining individual word timestamps across recording chunk overlaps.
    from gigaam.onnx_utils import OnnxGigaAMStreaming
    raw = sys.stdin.buffer.read(32 * 96000 + 1)
    if len(raw) % 2:
        raise ValueError('invalid recording window')
    words = []

    class AlignedStream(OnnxGigaAMStreaming):
        def __init__(self):
            super().__init__(models.asr_cfg, models.asr_sessions,
                             future_context_ms=320, word_timestamps=True)
            self.alignment = []

        def transcribe_partial(self, *args, **kwargs):
            result = super().transcribe_partial(*args, **kwargs)
            head = (result.get('raw') or next(iter(result.values()))) if isinstance(result, dict) else result
            self.alignment.extend(head.words or [])
            return result

    class AlignedTrack(module.TrackASR):
        def _end(self):
            decoder = self.stream
            phrases = super()._end()
            if decoder is not None and phrases and phrases[0].final:
                start, end = self.start_ms / 1000, self.last_voice_ms / 1000
                first = len(words)
                for idx, w in enumerate(decoder.alignment):
                    a = start if idx == 0 else start + float(w.start)
                    b = min(end, start + float(w.end))
                    if a >= end:
                        a = max(start, end - 0.04)
                    if clean(w.text):
                        words.append({"word": clean(w.text), "start": a, "end": max(a + 0.001, b)})
                if len(words) > first:
                    words[first]['boundary'] = True
                    words[first]['vector'] = voice(models, pcm, self.start_ms, self.last_voice_ms)
            return phrases

    models.asr_stream = AlignedStream
    recognizer = AlignedTrack(models, settings)
    pcm = samples(raw)
    recognizer.feed(pcm, 0)
    recognizer.close()
    json.dump(words, sys.stdout, ensure_ascii=True, allow_nan=False)


def read_packets(pipe):
    # One 100 ms tick, little endian. Only the server assigns track IDs.
    while header := pipe.read(6):
        mask, n, ms = struct.unpack('<BBI', header)
        if not 1 <= mask <= 15 or n > 40:
            raise ValueError('invalid audio header')
        packet = {}
        for _ in range(n):
            key = pipe.read(36).rstrip(b'\0').decode('ascii')
            pcm = pipe.read(9600)
            if not key or key in packet or len(pcm) != 9600:
                raise ValueError('invalid microphone track')
            packet[key] = samples(pcm)
        yield mask, ms, packet


def warm_up(module, settings, models):
    import numpy as np
    samples(bytes(9600))
    # Exercise inference once before accepting a room. Never reuse this track.
    warm = module.TrackASR(models, settings)
    warm.stream = models.asr_stream()
    warm._asr(np.zeros(10240, dtype=np.float32))
    warm.close()


def room_stream(module, settings, models, translator, executor, track_factory=None):
    """One independent room. Send each decoded 100 ms packet in order."""
    import numpy as np
    silence = np.zeros(1600, dtype=np.float32)
    tracks = {}
    buffers = {}
    updates = []
    while True:
        mask, ms, packet = yield updates
        updates = []
        flush = packet is None
        if flush:
            packet = {}
        for key in packet:
            if key not in tracks:
                if len(tracks) >= 64:
                    raise RuntimeError('too many simultaneous microphone tracks')
                tracks[key] = ((track_factory or module.TrackASR)(models, settings),
                               LiveTranslation(translator, executor), ms)
        for key, (asr, live, last) in list(tracks.items()):
            if key in packet:
                tracks[key] = (asr, live, ms)
                last = ms
            chunk = packet.get(key, silence)
            if models.voice is not None and not flush:
                buffers.setdefault(key, deque(maxlen=65)).append(chunk)
            if flush:
                live.discontinuity()
                phrases = asr.close()
            else:
                phrases = asr.feed(chunk, ms)
            if not phrases:
                phrases = [module.Phrase(ms, ms, '', False)]
            for phrase in phrases:
                text = clean(phrase.text)
                # Retain the source for server-side summaries even when all
                # participants have selected translated captions.
                row = live.advance(text, mask | live.original, phrase.final, phrase.start_ms)
                if row:
                    if phrase.final and text and key in buffers:
                        base = ms + (0 if flush else 100) - 100 * len(buffers[key])
                        row['vector'] = voice(models, np.concatenate(buffers[key]),
                                              max(0, phrase.start_ms-base), phrase.end_ms-base)
                    updates.append(dict(row, speaker=key))
            if flush:
                buffers.pop(key, None)
                if live.active or live.pending:
                    tracks[key] = ((track_factory or module.TrackASR)(models, settings), live, last)
                else:
                    del tracks[key]
            elif ms - last > 2000 and not live.active and not live.pending and asr.stream is None:
                del tracks[key]
                buffers.pop(key, None)


def stream(module, settings, models, translator, executor):
    warm_up(module, settings, models)
    room = room_stream(module, settings, models, translator, executor)
    next(room)
    print("ready", flush=True)
    for packet in read_packets(sys.stdin.buffer):
        updates = room.send(packet)
        print(json.dumps(updates, ensure_ascii=False, separators=(',', ':')), flush=True)


def main():
    if len(sys.argv) not in (2, 4) or not Path(sys.argv[1]).is_absolute():
        raise ValueError('expected absolute GigaAM-v4 directory')
    # Some export/runtime libraries print their own status. Reserve stdout
    # exclusively for the adapter protocol.
    from contextlib import redirect_stdout
    with redirect_stdout(sys.stderr):
        module, settings, models = load(Path(sys.argv[1]))
    if len(sys.argv) == 2:
        archive(module, settings, models)
        return
    if not Path(sys.argv[2]).is_absolute() or sys.argv[3] not in ('ru', 'en'):
        raise ValueError('expected translation models and GigaAM input language')
    translator = Translator(Path(sys.argv[2]), sys.argv[3])
    with ThreadPoolExecutor(max_workers=1) as executor:
        stream(module, settings, models, translator, executor)


if __name__ == '__main__':
    main()
