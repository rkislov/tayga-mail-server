#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""A local Unix socket or mutually authenticated TLS endpoint for Gomon ASR."""

import argparse
import asyncio
import copy
import importlib.util
import io
import itertools
import json
import os
import queue
import ssl
import struct
import threading
import time
from concurrent.futures import Future, ThreadPoolExecutor
from pathlib import Path


def packet_features(batch, torch):
    """Run the pinned, uncentered log-mel transform once per equal window size.

    Keep the fractional hop with its microphone. Padding a short final
    window to a neighbour's length would introduce spurious speech frames.
    """
    groups = {}
    packets = [None] * len(batch)
    for i, (stream, wave, final, _) in enumerate(batch):
        stream._samples += wave.numel()
        data = wave if stream._wave is None else torch.cat((stream._wave, wave))
        frames = max(0, (len(data) - stream._nfft) // stream._hop + 1)
        stream._wave = data[frames * stream._hop :].clone()
        if not frames:
            packets[i] = stream._wave.new_empty(
                1, stream.model.cfg.preprocessor.features, 0
            )
            continue
        count = (frames - 1) * stream._hop + stream._nfft
        groups.setdefault(count, []).append((i, data[:count]))
    for count, group in groups.items():
        audio = torch.stack([x for _, x in group])
        features, _ = batch[0][0].model.preprocessor(
            audio, torch.full((len(group),), count)
        )
        for (i, _), row in zip(group, features.split(1), strict=True):
            packets[i] = row
    return [
        (features, stream.encoder_state, final, stream._lang_embedding)
        for features, (stream, _, final, _) in zip(packets, batch, strict=True)
    ]


class Batch:
    """Many Gomon tracks, one model. Only the owner thread runs the encoder."""

    def __init__(self, models, width, delay, apple=None):
        self.width = width
        self.delay = delay
        self.requests = queue.PriorityQueue()
        # At most one waiting batch between the GPU and CPU. A room cannot
        # submit a second packet until its first result has been published.
        self.encoded = queue.Queue(maxsize=1)
        self.order = itertools.count()
        self.clock = threading.local()
        self.calls = self.items = self.peak = 0
        base = models.asr_stream()
        if not models.asr_sessions["manifest"].get("batched"):
            raise ValueError("use prepare-gigaam.py --batch for the speech node")
        if (
            next(iter(base._decoders)) != "raw"
            or base.model.language_fusion is not None
        ):
            raise ValueError("expected the pinned GigaAM-v4 RNNT raw decoder")
        if models.future_ms != 320 or base.model.preprocessor.center:
            raise ValueError("expected GigaAM-v4 320 ms without centered windows")
        self.encoder = base.model.encoder
        self.apple = apple
        self.ready = Future()
        self.head, self.decoder = base._decoders["raw"]
        owner = self

        class Stream(models._Stream):
            def __init__(self):
                super().__init__(
                    models.asr_cfg,
                    models.asr_sessions,
                    future_context_ms=models.future_ms,
                    _model=base.model,
                )
                # Gomon takes the first (raw) head. Never decode the discarded second head.
                self._decoders = {"raw": (owner.head, owner.decoder)}

            def transcribe_partial(self, waveform, final=False):
                # Gomon flushes a final tail of 1..9 VAD windows with an
                # empty packet immediately afterwards. It cannot fill a new
                # 32-frame step on its own. Submit it once with final=True.
                if not final and 0 < waveform.numel() < 5120:
                    self.tail = waveform
                    return {"raw": ""}
                if final and hasattr(self, "tail"):
                    waveform = self.tail
                    del self.tail
                result = Future()
                # First words have a small head start. Aging bounds the
                # penalty for an already active speaker or a final flush.
                delay = (
                    0.16 if self.decoder_states["raw"].published and not final else 0
                )
                owner.requests.put(
                    (
                        getattr(owner.clock, "due", time.monotonic()) + delay,
                        next(owner.order),
                        (self, waveform, final, result),
                    )
                )
                return result.result()

        models.asr_stream = Stream
        self.thread = threading.Thread(
            target=self.run, name="gigaam-batch", daemon=True
        )
        self.thread.start()
        self.ready.result()
        threading.Thread(
            target=self.decode_loop, name="gigaam-rnnt", daemon=True
        ).start()

    def run(self):
        import torch

        try:
            if self.apple:
                path = Path(__file__).with_name("gigaam_apple.py")
                spec = importlib.util.spec_from_file_location("accelerator", path)
                backend = importlib.util.module_from_spec(spec)
                spec.loader.exec_module(backend)
                self.encoder = backend.Encoder(self.apple, self.encoder)
            self.ready.set_result(None)
        except Exception as exc:  # noqa: BLE001
            self.ready.set_exception(exc)
            return
        with torch.inference_mode():
            while True:
                batch = [self.requests.get()[2]]
                stop = time.monotonic() + self.delay
                while len(batch) < self.width:
                    try:
                        batch.append(
                            self.requests.get(timeout=max(0, stop - time.monotonic()))[
                                2
                            ]
                        )
                    except queue.Empty:
                        break
                try:
                    packets = packet_features(batch, torch)
                    self.encoded.put((batch, *self.encoder.forward_many(packets)))
                except Exception as exc:  # noqa: BLE001
                    self.fail(batch, exc)

    @staticmethod
    def fail(batch, exc):
        for _, _, _, reply in batch:
            if not reply.done():
                reply.set_exception(exc)

    def decode_loop(self):
        import torch

        with torch.inference_mode():
            while True:
                batch, encoded, lengths = self.encoded.get()
                try:
                    self.decode(batch, torch, encoded, lengths)
                except Exception as exc:  # noqa: BLE001
                    self.fail(batch, exc)

    def decode(self, batch, torch, encoded, lengths):
        if encoded.shape[-1]:
            states = [s.decoder_states["raw"] for s, *_ in batch]
            self.decoder.decode(self.head, encoded, torch.from_numpy(lengths), states)
            used = int((lengths > 0).sum())
            self.calls += 1
            self.items += used
            self.peak = max(self.peak, used)
        for stream, _, final, reply in batch:
            reply.set_result(stream._publish_packet(final))


def tls_address(args):
    if not args.listen:
        if args.socket.parent.stat().st_mode & 0o077 or args.socket.exists():
            raise ValueError("use an unused socket path within a private directory")
        return None
    if not all((args.ca, args.cert, args.key)):
        raise ValueError(
            "TCP requires a dedicated client CA, server certificate and key"
        )
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    ctx.minimum_version = ssl.TLSVersion.TLSv1_3
    ctx.verify_mode = ssl.CERT_REQUIRED
    ctx.load_verify_locations(cafile=args.ca)
    ctx.load_cert_chain(args.cert, args.key)
    return ctx


class LiveBudget:
    """Optional live-only recovery. Always expose a gap to the receiver."""

    def __init__(self, limit_ms):
        self.limit = limit_ms / 1000
        self.epoch = None
        self.gap_start = 0
        self.skipped = 0

    def advance(self, stamp_ms, now):
        offset = now - stamp_ms / 1000
        self.epoch = offset if self.epoch is None else min(self.epoch, offset)
        lag = offset - self.epoch
        due = now - min(3.0, lag)
        if self.skipped:
            self.skipped += 100
            if lag > 0.15 and self.skipped < 5000:
                return due, "skip", 0
            gap, self.skipped = self.skipped, 0
            return due, "resume", gap
        if self.limit and lag > self.limit:
            self.gap_start = stamp_ms
            self.skipped = 100
            return due, "flush", 0
        return due, "run", 0


def warm_up(adapter, module, settings, models, reason):
    """Touch the live inference paths without opening a room or retaining audio."""
    started = time.monotonic()
    result = "error"
    try:
        # The adapter drives the streaming encoder and RNNT decoder directly,
        # since VAD would filter out silence. Exercise Silero separately.
        adapter.warm_up(module, settings, models)
        track = module.TrackASR(models, settings)
        track.feed(adapter.samples(bytes(9600)), 0)
        track.close()
        if models.voice is not None:
            models.voice(adapter.samples(bytes(96000)))
        result = "ok"
    except Exception:  # noqa: BLE001
        # Startup must still fail closed. An idle probe is best effort.
        if reason == "startup":
            raise
    finally:
        elapsed = round((time.monotonic() - started) * 1000)
        print(f"warmup={reason} result={result} elapsed_ms={elapsed}", flush=True)


async def serve(
    args,
    adapter,
    module,
    settings,
    models,
    batch,
    translator,
    workers,
    translations,
    tls,
):
    active = accepted = high = 0
    loop = asyncio.get_running_loop()
    idle_timer = warming = None

    def arm_warmup():
        nonlocal idle_timer
        if (
            args.idle_warm_seconds
            and not active
            and warming is None
            and server.is_serving()
        ):
            idle_timer = loop.call_later(args.idle_warm_seconds, begin_warmup)

    def begin_warmup():
        nonlocal warming
        warming = loop.run_in_executor(
            workers, warm_up, adapter, module, settings, models, "idle"
        )
        warming.add_done_callback(end_warmup)

    def end_warmup(_):
        nonlocal warming
        warming = None
        arm_warmup()

    class Track(module.TrackASR):
        # The first 320 ms yield just 31 mel frames (20 ms window,
        # 10 ms hop). Wait one VAD window longer on the first step to
        # run an actual 32-frame inference instead of waiting 640 ms.
        def __init__(self, models, settings):
            super().__init__(models, copy.copy(settings))
            self.st.future_ms = settings.future_ms + 10

        def _asr(self, x):
            self.st.future_ms = settings.future_ms
            return super()._asr(x)

        def _end(self):
            result = super()._end()
            self.st.future_ms = settings.future_ms + 10
            return result

    def execute(room, packet, due):
        batch.clock.due = due
        tick = (
            packet
            if isinstance(packet, tuple)
            else next(adapter.read_packets(io.BytesIO(packet)))
        )
        return (
            json.dumps(
                room.send(tick),
                ensure_ascii=False,
                allow_nan=False,
                separators=(",", ":"),
            ).encode()
            + b"\n"
        )

    async def client(reader, writer):
        nonlocal active, accepted, high
        if active >= args.rooms:
            writer.write(b"busy\n")
            writer.close()
            return
        if idle_timer is not None:
            idle_timer.cancel()
        active += 1
        high = max(active, high)
        accepted += 1
        try:
            room = adapter.room_stream(
                module, settings, models, translator, translations, Track
            )
            next(room)
            writer.write(f"ready {args.source} {args.rooms}\n".encode())
            await writer.drain()
            # Keep the handshake fast. Concurrent arrivals share the same
            # probe and must never cancel it when one of them disconnects.
            if warming is not None:
                await asyncio.shield(warming)
            budget = LiveBudget(args.live_lag_ms)
            while True:
                async with asyncio.timeout(15):
                    header = await reader.readexactly(6)
                    mask, n, stamp = struct.unpack("<BBI", header)
                    if not 1 <= mask <= 15 or n > 40:
                        raise ValueError("invalid batch")
                    packet = header + await reader.readexactly(n * 9636)
                due, action, gap = budget.advance(stamp, time.monotonic())
                if action == "flush":
                    # Finalize the accepted audio before separating contexts.
                    result = await loop.run_in_executor(
                        workers, execute, room, (mask, stamp, None), due
                    )
                elif action == "skip":
                    result = b"[]\n"
                else:
                    if gap:
                        result = (
                            json.dumps(
                                [{"ms": budget.gap_start, "gap_ms": gap}]
                            ).encode()
                            + b"\n"
                        )
                    else:
                        result = await loop.run_in_executor(
                            workers, execute, room, packet, due
                        )
                writer.write(result)
                await asyncio.wait_for(writer.drain(), 6)
        except (asyncio.IncompleteReadError, ConnectionError):
            pass
        except Exception as exc:  # noqa: BLE001
            print("speech error", type(exc).__name__, flush=True)
        finally:
            writer.close()
            active -= 1
            if active == 0:
                arm_warmup()
                print(
                    f"rooms={accepted} peak={high} calls={batch.calls} "
                    f"items={batch.items} max_batch={batch.peak}",
                    flush=True,
                )

    if tls is None:
        server = await asyncio.start_unix_server(client, path=args.socket, backlog=256)
    else:
        host, port = args.listen.rsplit(":", 1)
        server = await asyncio.start_server(
            client,
            host.strip("[]"),
            int(port),
            ssl=tls,
            ssl_handshake_timeout=5,
            backlog=256,
        )
    async with server:
        print("ready", flush=True)
        arm_warmup()
        try:
            await server.serve_forever()
        finally:
            if idle_timer is not None:
                idle_timer.cancel()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    addr = parser.add_mutually_exclusive_group(required=True)
    addr.add_argument("--socket", type=Path)
    addr.add_argument("--listen", help="host:port, requires mutual TLS")
    for key in ("ca", "key", "cert"):
        parser.add_argument("--" + key, type=Path)
    parser.add_argument("--model", type=Path, required=True)
    parser.add_argument("--translations", type=Path, required=True)
    parser.add_argument("--source", choices=["ru", "en"], default="ru")
    parser.add_argument(
        "--apple",
        action="store_true",
        help="use the optional Apple Silicon MLX encoder",
    )
    parser.add_argument("--rooms", type=int, default=64)
    parser.add_argument("--batch", type=int, default=6)
    parser.add_argument("--wait-ms", type=float, default=2)
    parser.add_argument(
        "--idle-warm-seconds",
        type=int,
        default=120,
        help="refresh model weights after this many seconds without rooms (0 disables)",
    )
    parser.add_argument(
        "--live-lag-ms",
        type=int,
        default=0,
        help="opt in to explicit transcript gaps on overload (500..3000 ms, off by default)",
    )
    args = parser.parse_args()
    if args.idle_warm_seconds and not 30 <= args.idle_warm_seconds <= 86400:
        parser.error("idle warm interval must be 0 or 30..86400 seconds")
    if args.live_lag_ms and not 500 <= args.live_lag_ms <= 3000:
        parser.error("live lag must be 0 or 500..3000 ms")
    if (
        not 1 <= args.rooms <= 250
        or not 1 <= args.batch <= 32
        or not 0 <= args.wait_ms <= 20
    ):
        parser.error("expected 1..250 rooms, batch 1..32 and wait 0..20 ms")
    os.umask(0o077)
    tls = tls_address(args)
    spec = importlib.util.spec_from_file_location(
        "adapter", Path(__file__).with_name("tayga-captions.py")
    )
    adapter = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(adapter)
    import torch

    # Tiny mel/decoder tensors compete with concurrent RTP and VAD on the host.
    torch.set_num_threads(1)
    torch.set_num_interop_threads(1)
    module, settings, models = adapter.load(args.model)
    prototype = models.vad()

    def vad():
        # Session weights can be shared. Context and state belong to the microphone.
        result = copy.copy(prototype)
        result.state, result.ctx = prototype.state.copy(), prototype.ctx.copy()
        return result

    models.vad = vad
    batch = Batch(
        models,
        args.batch,
        args.wait_ms / 1000,
        args.model / "apple.npz" if args.apple else None,
    )
    warm_up(adapter, module, settings, models, "startup")
    translator = adapter.Translator(args.translations, args.source)
    # Room tasks may block on the batch owner. Keep translation off this pool.
    with (
        ThreadPoolExecutor(max_workers=2 * args.batch + 2) as workers,
        ThreadPoolExecutor(max_workers=2) as translations,
    ):
        asyncio.run(
            serve(
                args,
                adapter,
                module,
                settings,
                models,
                batch,
                translator,
                workers,
                translations,
                tls,
            )
        )


if __name__ == "__main__":
    main()
