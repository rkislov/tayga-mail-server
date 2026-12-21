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
import re
import struct
import tarfile
import time
import unicodedata
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path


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


def distance(reference, hypothesis):
    """Bit-parallel Levenshtein (Myers), with an arbitrary-width Python int.

    Only the total is needed here. Avoid a Python inner loop over millions
    of reference/hypothesis word pairs in each of the 250 long recordings.
    """
    if not reference:
        return len(hypothesis)
    pattern = {}
    for i, word in enumerate(reference):
        pattern[word] = pattern.get(word, 0) | (1 << i)
    plus, minus = -1, 0
    score, top = len(reference), 1 << (len(reference) - 1)
    for word in hypothesis:
        equal = pattern.get(word, 0)
        x = equal | minus
        d = (((equal & plus) + plus) ^ plus) | equal
        down = minus | ~(d | plus)
        up = d & plus
        score += int(bool(down & top)) - int(bool(up & top))
        down = (down << 1) | 1
        plus = (up << 1) | ~(x | down)
        minus = x & down
    return score


def timing_stats(ages):
    present = sorted(v for v in ages if v is not None and v >= 0)
    return dict(
        total=len(ages),
        missing=len(ages) - len(present),
        within_3s=sum(v <= 3000000 for v in present),
        **{
            name: present[(len(present) * q - 1) // 100] / 1e6 if present else None
            for name, q in (("p50_s", 50), ("p95_s", 95), ("max_s", 100))
        },
    )


def continuous_report(log, corpus, output=None):
    """Match all complete source files to each room, without aligning on hypotheses."""
    if not corpus:
        raise ValueError("the continuous test needs its original corpus")
    import csv
    from bisect import bisect_right

    def unique(pattern):
        rows = re.findall(pattern, log)
        if sorted(int(r[0]) for r in rows) != list(range(250)):
            raise ValueError(
                "missing or duplicate measurements for " + pattern.split("=")[0]
            )
        return {int(i): rest for i, *rest in rows}

    def metric(name):
        values = re.findall(r"(?<!\w)" + name + r"=(\d+)", log)
        if len(values) != 1:
            raise ValueError("missing or duplicate " + name)
        return int(values[0])

    lists = unique(
        r"playlist=(\d+) audio_ticks=(\d+) total_ticks=(\d+) files=\[([\d ]+)\]"
    )
    finals = unique(r'room=(\d+) state=(\w+) clip=\d+ first_us=\d+ final="([^"]*)"')
    cutoff = unique(r'cutoff_room=(\d+) final="([^"]*)"')
    screens = unique(r"room=(\d+) frame_us=(\d+) lines=(\d+)")
    gaps = unique(r"missing_room=(\d+) gap_ms=(\d+)")
    references = (corpus / "references.txt").read_text(encoding="utf-8").splitlines()
    onsets = json.loads((corpus / "onsets.json").read_text(encoding="utf-8"))
    ticks = [((corpus / f"{i}.pcm").stat().st_size + 1919) // 1920 for i in range(250)]
    if len(references) != 250 or len(onsets) != 250 or None in onsets:
        raise ValueError("need a reference and onset for every file")
    phrases = [[] for _ in range(250)]
    for i, start, shown in re.findall(
        r"panel=(\d+) phrase_us=(-?\d+) drawn_us=(\d+)", log
    ):
        phrases[int(i)].append((int(start), int(shown)))

    total = int(lists[0][1])
    rows, first, ages = [], [], []
    for i in range(250):
        used, budget, files = lists[i]
        starts, expected, cursor = [], [], 0
        for clip in map(int, files.split()):
            starts.append(cursor * 20000 + onsets[clip] * 1000)
            expected.extend(words(references[clip]))
            cursor += ticks[clip]
        if (
            cursor != int(used)
            or total != int(budget)
            or not 0 <= total - cursor < min(ticks)
        ):
            raise ValueError(f"incomplete playlist in room {i}")
        # Gomon includes up to 256 ms of pre-roll in a phrase start.
        # Associate starts with source files, without inspecting the text.
        # Ambiguous or absent starts may not improve the success rate.
        times = [None] * len(starts)
        for start, drawn in phrases[i]:
            index = bisect_right(starts, start + 400000) - 1
            if index < 0:
                continue
            age = drawn - starts[index]
            if age >= 0 and (times[index] is None or age < times[index]):
                times[index] = age
        first.append(int(screens[i][0]) - starts[0] if int(screens[i][0]) else None)
        ages.extend(times)
        state, text = finals[i]
        finish = distance(expected, words(text))
        at_end = (
            distance(expected, words(cutoff[i][0])) if cutoff[i][0] != text else finish
        )
        visibility = timing_stats(times)
        rows.append(
            {
                "room": i,
                "status": state,
                "clips": len(times),
                "input_ms": cursor * 20,
                "words": len(expected),
                "errors_at_cutoff": at_end,
                "errors_after_drain": finish,
                "gap_ms": int(gaps[i][0]),
                "lines": int(screens[i][1]),
                "first_frame_ms": first[-1] / 1000 if first[-1] is not None else None,
                "clips_in_time": visibility["within_3s"],
                "unpaired": visibility["missing"],
                "max_clip_delay_s": visibility["max_s"],
            }
        )
    intervals = [
        dict(
            zip(
                (
                    "second",
                    "alive",
                    "queue_ms",
                    "responses",
                    "within_3s",
                    "p95_us",
                    "max_us",
                    "late_ticks",
                    "missed_ticks",
                    "wall_ms",
                ),
                map(int, r),
                strict=True,
            )
        )
        for r in re.findall(
            r"interval_s=(\d+) alive=(\d+) depth_ms=(\d+) responses=(\d+) "
            r"on_time=(\d+) p95_us=(\d+) max_us=(\d+) late_ticks=(\d+) "
            r"missed=(\d+) wall_ms=(\d+)",
            log,
        )
    ]
    seconds = total // 50
    if [r["second"] for r in intervals] != [*range(30, seconds, 30), seconds]:
        raise ValueError("incomplete time series")
    renders = [
        tuple(map(int, row))
        for row in re.findall(
            r"draws=(\d+) timely=(\d+) ui_p95_us=(\d+) ui_max_us=(\d+)", log
        )
    ]
    if not renders or sum(r["gap_ms"] for r in rows) != metric("skipped_ms"):
        raise ValueError("incomplete frontend or gap data")
    missed = metric("missed_ticks")
    source = {
        "packets": metric("source_packets"),
        "missed_ticks": missed,
        "missed_ms_per_room": missed * 20,
        "peak_lateness_ms": metric("peak_lateness_ms"),
        "late_packets_per_room": intervals[-1]["late_ticks"],
    }
    if (
        missed % 3
        or source["packets"] * 3 != (total - missed) * len(rows)
        or missed != intervals[-1]["missed_ticks"]
    ):
        raise ValueError("inconsistent source clock")
    coalesced = [int(x) for x in re.findall(r"coalesced=(\d+)", log)]
    if len(coalesced) != len(renders):
        raise ValueError("missing viewer data")
    n = sum(r["words"] for r in rows)
    at_end = sum(r["errors_at_cutoff"] for r in rows)
    finish = sum(r["errors_after_drain"] for r in rows)
    result = {
        "rooms": len(rows),
        "ready": metric("ready"),
        "duration_s": seconds,
        "source": source,
        "elapsed_ms": metric("elapsed_ms"),
        "files": len(ages),
        "words": n,
        "completed": sum(r["status"] == "ready" and r["lines"] > 0 for r in rows),
        "errors": at_end,
        "wer": 100 * at_end / n,
        "wer_after_drain": 100 * finish / n,
        "errors_after_drain": finish,
        "rooms_wer_at_most_10": sum(
            r["errors_at_cutoff"] * 10 <= r["words"] for r in rows
        ),
        "gaps": metric("live_gaps"),
        "gap_ms": metric("skipped_ms"),
        "rooms_with_gaps": sum(r["gap_ms"] > 0 for r in rows),
        "streams_with_stalls": metric("gap_over_150ms"),
        "worst_stall_ms": metric("worst_gap_ms"),
        "input_audio_ms": sum(r["input_ms"] for r in rows),
        "peak_queue_ms": metric("peak_frames") * 20,
        "queue_full": metric("queue_full"),
        "first_frame_from_vad": timing_stats(first),
        "clip_starts": timing_stats(ages),
        "asr": {
            "total": metric("updates"),
            "within_3s": metric("update_within3s"),
            "p95_s": metric("update_p95_us") / 1e6,
            "max_s": metric("update_max_us") / 1e6,
        },
        "draws": {
            "total": sum(r[0] for r in renders),
            "within_3s": sum(r[1] for r in renders),
            "coalesced": sum(coalesced),
            "slowest_viewer_p95_s": max(r[2] for r in renders) / 1e6,
            "max_s": max(r[3] for r in renders) / 1e6,
        },
        "intervals": intervals,
    }
    result["targets"] = {
        "full_load": seconds == 900
        and result["ready"] == result["completed"] == 250
        and all(
            r["alive"] == 250
            and r["responses"] > 0
            and abs(r["wall_ms"] - 1000 * r["second"]) < 1000
            for r in intervals
        ),
        "continuity": result["gaps"]
        == result["queue_full"]
        == missed
        == result["streams_with_stalls"]
        == 0,
        "wer": result["wer"] <= 10,
        "first_frame": result["first_frame_from_vad"]["within_3s"] == 250,
        "all_updates": all(
            result[key]["within_3s"] == result[key]["total"] > 0
            for key in ("draws", "asr", "clip_starts")
        ),
    }
    if output:
        with output.open("x", encoding="utf-8", newline="") as file:
            table = csv.DictWriter(file, fieldnames=list(rows[0]))
            table.writeheader()
            table.writerows(rows)
    return result


def summarize(path, corpus=None, output=None):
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
    if "playlist=" in log:
        return continuous_report(log, corpus, output)
    if output:
        raise ValueError("--room-csv requires a continuous test log")
    headers = re.findall(r'rooms=(\d+) ready=(\d+) busy=(\d+)', log)
    if len(headers) != 1:
        raise ValueError('expected one capacity run')
    count, ready, busy = map(int, headers[0])
    rows = re.findall(r'room=(\d+) state=(\w+) clip=(\w+) first_us=(\d+) final="([^"]*)"', log)
    panels = re.findall(r'room=(\d+) frame_us=(\d+) lines=(\d+)', log)
    for batch in (rows, panels):
        if sorted(int(r[0]) for r in batch) != list(range(count)):
            raise ValueError('missing or duplicate rooms')
    result = {"rooms": count, "ready": ready, "busy": busy, "final": 0, "exact": 0, "n": 0,
                  "errors": 0, "sub": 0, "delete": 0, "insert": 0}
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
        result["cutoff"] = {"final": sum(bool(line) for _, line in cutoff),
                                "errors": edits, "wer": 100 * edits / result["n"]}
        for key in ('peak_frames', 'last_final_ms', 'elapsed_ms', 'late_sender_ticks',
                    'queue_full', 'gap_over_150ms', 'worst_gap_ms'):
            result[key] = int(re.search(key+r'=(\d+)', log)[1])
    timing = re.search(r'updates=(\d+) update_within3s=(\d+) update_p95_us=(\d+) update_max_us=(\d+)', log)
    if timing:
        total, within, p95, worst = map(int, timing.groups())
        result["asr_updates"] = {"total": total, "within_3s": within, "p95_s": p95/1e6, "max_s": worst/1e6}
    result["transcripts"] = sum(int(row[2]) > 0 for row in panels)
    if timing and cutoff and "frame_from_vad" in result:
        result["targets"] = {
            "all_rooms": count == ready == result["transcripts"] == result["cutoff"]["final"] == 250
                      and all(row[1] == "ready" for row in rows),
            "wer": result["cutoff"]["wer"] <= 10,
            "first_from_voice": result["frame_from_vad"]["within_3s"] == count,
            "first_from_input": result["frame"]["within_3s"] == count,
            "every_asr_response": total > 0 and within == total,
        }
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
        return {"file": name, "samples": len(pcm)//6, "n": len(ref), "errors": dist, "sub": sub,
                    "delete": delete, "insert": ins, "empty": int(not hyp)}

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
                mask, n, _ms = struct.unpack('<BBI', header)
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
    parser.add_argument("--room-csv", type=Path, help="new metrics-only CSV for a continuous log")
    parser.add_argument("--qualify", action="store_true", help="return nonzero unless all 15-minute targets passed")
    args = parser.parse_args()
    if (args.room_csv or args.qualify) and not args.log:
        parser.error("--room-csv and --qualify require --log")
    if args.fleurs and args.corpus:
        prepare(args.fleurs, args.corpus)
        return
    if args.log:
        report = summarize(args.log, args.corpus, args.room_csv)
        print(json.dumps(report))
        if args.qualify and ("intervals" not in report or not all(report["targets"].values())):
            raise SystemExit(1)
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
