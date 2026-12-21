#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Local-only caption qualification: FLEURS ru_ru WER or a socket for the SFU test."""
import argparse
import asyncio
import copy
import hashlib
import importlib.util
import io
import json
import os
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import re
import struct
import tarfile
import time
import unicodedata


def words(line):
    normalized = unicodedata.normalize("NFC", line).casefold().replace("ё", "е")
    return re.findall(r"[^\W_]+", normalized.replace("\u0301", ""))


def errors(ref, hyp):
    """Minimum edit distance. Return distance, substitutions, deletions, insertions."""
    prev = [(i, 0, 0, i) for i in range(len(hyp) + 1)]
    for j, a in enumerate(ref, 1):
        row = [(j, 0, j, 0)]
        for i, b in enumerate(hyp, 1):
            if a == b:
                row.append(prev[i-1])
                continue
            candidates = []
            for op, state in enumerate((prev[i-1], prev[i], row[-1]), 1):
                cell = list(state)
                cell[0] += 1
                cell[op] += 1
                candidates.append(tuple(cell))
            row.append(min(candidates, key=lambda x: x[0]))
        prev = row
    return prev[-1]


def summarize(path, corpus=None):
    """Include every room in the denominator, even on an empty final."""
    references = {
        'goal': 'Наша цель проверить качество звука',
        'topic': 'Обсудим запуск проекта',
        'question': 'Когда будет готов отчёт',
        'decision': 'Решили провести проверку в пятницу',
    }
    if corpus:
        references = {str(i): ref for i, ref in enumerate(
            (corpus / 'references.txt').read_text(encoding="utf-8").splitlines())}
    log = path.read_text(encoding="utf-8")
    headers = re.findall(r'rooms=(\d+) ready=(\d+) busy=(\d+)', log)
    if len(headers) != 1:
        raise ValueError('expected one capacity run')
    count, ready, busy = map(int, headers[0])
    rows = re.findall(r'room=(\d+) state=(\w+) clip=(\w+) first_us=(\d+) final="([^"]*)"', log)
    panels = re.findall(r'room=(\d+) frame_us=(\d+) lines=(\d+)', log)
    for batch in (rows, panels):
        if sorted(int(r[0]) for r in batch) != list(range(count)):
            raise ValueError('missing or duplicate rooms')
    result = dict(rooms=count, ready=ready, busy=busy, final=0, exact=0, n=0,
                  errors=0, sub=0, delete=0, insert=0)
    for _, _, clip, _, line in rows:
        ref, hyp = words(references[clip]), words(line)
        dist, sub, delete, insert = errors(ref, hyp)
        result["n"] += len(ref)
        result["final"] += bool(hyp)
        result["exact"] += dist == 0
        result["errors"] += dist
        result["sub"] += sub
        result["delete"] += delete
        result["insert"] += insert
    result["wer"] = 100 * result["errors"] / result["n"]

    def delays(values):
        present = sorted(v for v in values if v > 0)
        return dict(missing=count-len(present), within_3s=sum(v <= 3000000 for v in present),
                    **{label: present[(len(present)*q-1)//100]/1e6 if present else None
                       for label, q in (("p50_s", 50), ("p95_s", 95), ("max_s", 100))})

    result["data_channel"] = delays(int(row[3]) for row in rows)
    result["frame"] = delays(int(row[1]) for row in panels)
    if corpus and (corpus/'onsets.json').exists():
        onsets = json.loads((corpus/'onsets.json').read_text(encoding="utf-8"))
        result["frame_from_vad"] = delays(
            int(ts) - onsets[int(i)] * 1000 if int(ts) and onsets[int(i)] is not None else 0
            for i, ts, _ in panels)
    # Do not let a slow catch-up pass as real-time transcription.
    cutoff = re.findall(r'cutoff_room=(\d+) final="([^"]*)"', log)
    if cutoff:
        if sorted(int(i) for i, _ in cutoff) != list(range(count)):
            raise ValueError('incomplete cutoff measurements')
        clips = {i: clip for i, _, clip, _, _ in rows}
        edits = sum(errors(words(references[clips[i]]), words(line))[0] for i, line in cutoff)
        result["cutoff"] = dict(final=sum(bool(line) for _, line in cutoff),
                                errors=edits, wer=100 * edits / result["n"])
        for key in ('peak_frames', 'last_final_ms', 'elapsed_ms', 'late_sender_ticks',
                    'queue_full', 'gap_over_150ms', 'worst_gap_ms'):
            result[key] = int(re.search(key+r'=(\d+)', log)[1])
    timing = re.search(r'updates=(\d+) update_within3s=(\d+) update_p95_us=(\d+) update_max_us=(\d+)', log)
    if timing:
        total, within, p95, worst = map(int, timing.groups())
        result["asr_updates"] = dict(total=total, within_3s=within, p95_s=p95/1e6, max_s=worst/1e6)
    result["transcripts"] = sum(int(row[2]) > 0 for row in panels)
    if timing and cutoff and "frame_from_vad" in result:
        result["targets"] = dict(
            all_rooms=count == ready == result["transcripts"] == result["cutoff"]["final"] == 250
                      and all(row[1] == "ready" for row in rows),
            wer=result["cutoff"]["wer"] <= 10,
            first_from_voice=result["frame_from_vad"]["within_3s"] == count,
            first_from_input=result["frame"]["within_3s"] == count,
            every_asr_response=total > 0 and within == total,
        )
    return result


def verify(path, expected):
    with path.open('rb') as f:
        if hashlib.file_digest(f, 'sha256').hexdigest() != expected:
            raise ValueError(f'wrong corpus digest: {path}')


def manifest(directory):
    verify(directory/'test.tsv', 'cd54f261220f49afbb4c128633a737eca4a22f6c0a8233d3cc891478d06676e6')
    verify(directory/'test.tar.gz', '8a0d6a0d23c3421f50c575bcf65d875cd19dadae2f7cabb415024f81b65178b1')
    refs = {}
    for row in (directory/'test.tsv').read_text(encoding="utf-8").splitlines():
        fields = row.split('\t')
        if len(fields) != 7 or fields[1] in refs:
            raise ValueError("invalid test manifest")
        refs[fields[1]] = words(fields[3])

    return refs


def pcm48(buf):
    import numpy as np
    import scipy.io.wavfile
    from scipy.signal import resample_poly

    sr, data = scipy.io.wavfile.read(io.BytesIO(buf))
    if sr != 16000 or data.ndim != 1 or data.dtype.kind != 'f':
        raise ValueError('expected FLEURS 16 kHz mono float WAV')
    return np.rint(resample_poly(data, 3, 1) * 32768).clip(-32768, 32767).astype('<i2').tobytes()


def prepare(directory, destination):
    # Deterministic, chosen by duration and filename before recognition.
    # Keep at least 10 seconds for the final after the last input.
    refs = manifest(directory)
    destination.mkdir(mode=0o700)
    selected = []
    with tarfile.open(directory/'test.tar.gz', 'r|gz') as archive:
        for entry in archive:
            if not entry.isfile():
                continue
            name = Path(entry.name).name
            pcm = pcm48(archive.extractfile(entry).read())
            if len(pcm) <= 960000:
                (destination / f"{len(selected)}.pcm").write_bytes(pcm)
                selected.append(name)
                if len(selected) == 250:
                    break
    if len(set(selected)) != 250:
        raise ValueError('incomplete test selection')
    (destination/'files.txt').write_text(''.join(f"{n}\n" for n in selected), encoding="utf-8")
    (destination/'references.txt').write_text(''.join(
        " ".join(refs[n])+"\n" for n in selected), encoding="utf-8")


def evaluate(directory, count, pool, make_room, adapter):
    refs = manifest(directory)

    def recognize(item):
        name, buf = item
        pcm = pcm48(buf)
        room = make_room()
        text = []
        for off in range(0, len(pcm) + 96000, 9600):
            chunk = adapter.samples(pcm[off:off+9600].ljust(9600, b'\0'))
            for event in room.send((1, off//96, {"speaker": chunk})):
                if event["final"]:
                    text.append(event["lines"]["ru"])
        ref, hyp = refs[name], words(" ".join(text))
        dist, sub, delete, ins = errors(ref, hyp)
        return dict(file=name, samples=len(pcm)//6, n=len(ref), errors=dist, sub=sub,
                    delete=delete, insert=ins, empty=int(not hyp))

    def files():
        seen = set()
        with tarfile.open(directory/'test.tar.gz', 'r|gz') as archive:
            for entry in archive:
                if not entry.isfile():
                    continue
                name = Path(entry.name).name
                if name not in refs or name in seen or entry.size > 8000000:
                    raise ValueError('unexpected audio entry')
                seen.add(name)
                yield name, archive.extractfile(entry).read()
        if seen != set(refs):
            raise ValueError("incomplete test set")

    from itertools import islice
    start = time.monotonic()
    totals = dict.fromkeys(('samples','n','errors','sub','delete','insert','empty'), 0)
    audio = files()
    done = 0
    while batch := list(islice(audio, count * 2)):
        for score in pool.map(recognize, batch):
            done += 1
            for key in totals:
                totals[key] += score[key]
            print(json.dumps(score), flush=True)
    totals.update(files=done, wer=100 * totals['errors']/totals['n'], wall_s=time.monotonic()-start)
    print(json.dumps(totals), flush=True)
    if totals["wer"] > 10:
        raise SystemExit(1)


async def serve(path, pool, make_room, adapter):
    # Test-only bridge. The caller creates a private directory. No TCP, no storage.
    if path.parent.stat().st_mode & 0o077 or path.exists():
        raise ValueError("expected an unused socket path in a private directory")

    def execute(room, packet):
        tick = next(adapter.read_packets(io.BytesIO(packet)))
        return json.dumps(room.send(tick), ensure_ascii=False, separators=(',', ':')).encode()+b'\n'

    async def client(reader, writer):
        room = make_room()
        loop = asyncio.get_running_loop()
        try:
            while True:
                header = await reader.readexactly(6)
                mask, n, ms = struct.unpack('<BBI', header)
                if mask != 1 or n > 1:
                    raise ValueError("only one Russian microphone per test room")
                packet = header + await reader.readexactly(n * 9636)
                result = await loop.run_in_executor(pool, execute, room, packet)
                writer.write(result)
                await writer.drain()
        except (asyncio.IncompleteReadError, ConnectionError):
            pass
        finally:
            writer.close()

    async with await asyncio.start_unix_server(client, path=path, backlog=256) as server:
        print("ready", flush=True)
        await server.serve_forever()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument('--fleurs', type=Path)
    mode.add_argument('--socket', type=Path)
    mode.add_argument('--log', type=Path)
    mode.add_argument('--onsets', type=Path, help='measure Silero speech onset in prepared PCM inputs')
    parser.add_argument('--corpus', type=Path, help='create 250 PCM inputs from --fleurs or score a --log against them')
    parser.add_argument('--threads', type=int, default=5, choices=range(1, 13))
    args = parser.parse_args()
    if args.fleurs and args.corpus:
        prepare(args.fleurs, args.corpus)
        return
    if args.log:
        print(json.dumps(summarize(args.log, args.corpus)))
        return
    spec = importlib.util.spec_from_file_location('adapter', Path(__file__).with_name('tayga-captions.py'))
    adapter = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(adapter)
    module, settings, models = adapter.load(Path(os.environ["TAYGA_TEST_SPEECH_MODEL"]))
    # The VAD ONNX session has explicit state inputs and outputs. No shared track history.
    vad = models.vad()

    def new_vad():
        other = copy.copy(vad)
        other.ctx, other.state = vad.ctx.copy(), vad.state.copy()
        return other

    models.vad = new_vad
    if args.onsets:
        def detect(path):
            signal = adapter.samples(path.read_bytes())
            detector = new_vad()
            for off in range(0, len(signal)-511, 512):
                if detector(signal[off:off+512]) >= settings.vad_on:
                    return off // 16
            return None

        stamps = [detect(args.onsets / f"{i}.pcm") for i in range(250)]
        (args.onsets/'onsets.json').write_text(json.dumps(stamps), encoding="utf-8")
        return
    adapter.warm_up(module, settings, models)
    translator = adapter.Translator(Path(os.environ["TAYGA_TEST_TRANSLATIONS"]), "ru")
    with ThreadPoolExecutor(max_workers=args.threads) as pool:
        def make_room():
            room = adapter.room_stream(module, settings, models, translator, None)
            next(room)
            return room
        if args.fleurs:
            evaluate(args.fleurs, args.threads, pool, make_room, adapter)
        else:
            asyncio.run(serve(args.socket, pool, make_room, adapter))


if __name__ == '__main__':
    main()
