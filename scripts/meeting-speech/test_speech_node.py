# SPDX-License-Identifier: Apache-2.0
"""Tests for local batched recognition. No audio leaves the process."""

import asyncio
import importlib.util
import io
import json
import os
import random
import tempfile
import unittest
from concurrent.futures import Future
from contextlib import redirect_stdout, suppress
from pathlib import Path
from types import SimpleNamespace
from unittest import mock


def load(filename):
    spec = importlib.util.spec_from_file_location(
        "unit", Path(__file__).with_name(filename)
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


node = load("tayga-speech-node.py")
scores = load("check-ru-speech.py")


class WarmupTest(unittest.IsolatedAsyncioTestCase):
    def test_synthetic_inference_vad_and_voice(self):
        adapter, module, models = mock.Mock(), mock.Mock(), mock.Mock()
        with redirect_stdout(io.StringIO()) as log:
            node.warm_up(adapter, module, None, models, "startup")
        adapter.warm_up.assert_called_once_with(module, None, models)
        adapter.samples.assert_has_calls([mock.call(bytes(9600)), mock.call(bytes(96000))])
        track = module.TrackASR.return_value
        track.feed.assert_called_once_with(adapter.samples.return_value, 0)
        track.close.assert_called_once()
        models.voice.assert_called_once_with(adapter.samples.return_value)
        self.assertRegex(log.getvalue(), r"^warmup=startup result=ok elapsed_ms=\d+\n$")

    def test_warmup_failure_is_fatal_only_at_startup(self):
        adapter = mock.Mock()
        adapter.warm_up.side_effect = ValueError("private diagnostic")
        with redirect_stdout(io.StringIO()) as log:
            with self.assertRaises(ValueError):
                node.warm_up(adapter, None, None, None, "startup")
            node.warm_up(adapter, None, None, None, "idle")
        self.assertNotIn("private diagnostic", log.getvalue())
        self.assertRegex(log.getvalue(), r"warmup=idle result=error elapsed_ms=\d+")

    async def test_only_one_idle_probe_and_immediate_handshake(self):
        args = SimpleNamespace(
            idle_warm_seconds=120, socket=None, source="ru", rooms=2, live_lag_ms=0
        )
        adapter = mock.MagicMock()
        module = SimpleNamespace(TrackASR=object)
        batch = SimpleNamespace(calls=0, items=0, peak=0)
        loop = asyncio.get_running_loop()
        probe = loop.create_future()
        server = mock.MagicMock()
        server.serve_forever = asyncio.Event().wait
        with (
            mock.patch.object(node.asyncio, "start_unix_server", return_value=server) as listen,
            mock.patch.object(loop, "call_later") as timer,
            mock.patch.object(loop, "run_in_executor", return_value=probe) as executor,
            redirect_stdout(io.StringIO()),
        ):
            serving = asyncio.create_task(
                node.serve(args, adapter, module, None, None, batch, None, None, None, None)
            )
            try:
                await asyncio.sleep(0)
                handler = listen.call_args.args[0]
                delay, start = timer.call_args.args
                self.assertEqual(delay, 120)
                start()
                executor.assert_called_once()
                self.assertEqual(executor.call_args.args[-1], "idle")
                # Both connections arrive while the idle probe is running.
                tasks = []
                for _ in range(2):
                    reader, writer = asyncio.StreamReader(), mock.Mock()
                    writer.drain = mock.AsyncMock()
                    reader.feed_eof()
                    tasks.append(asyncio.create_task(handler(reader, writer)))
                    await asyncio.sleep(0)
                    writer.write.assert_called_once_with(b"ready ru 2\n")
                    self.assertFalse(tasks[-1].done())
                tasks[0].cancel()
                with self.assertRaises(asyncio.CancelledError):
                    await tasks[0]
                self.assertFalse(probe.cancelled())
                timer.assert_called_once()
                probe.set_result(None)
                await tasks[1]
                self.assertEqual(timer.call_count, 2)
                # A subsequent room cancels the next timer before it fires.
                reader, writer = asyncio.StreamReader(), mock.Mock()
                writer.drain = mock.AsyncMock()
                timer.return_value.cancel.reset_mock()
                reader.feed_eof()
                await handler(reader, writer)
                timer.return_value.cancel.assert_called_once()
                executor.assert_called_once()
            finally:
                serving.cancel()
                with suppress(asyncio.CancelledError):
                    await serving


class NodeTest(unittest.TestCase):
    def test_live_budget_disabled_and_bounded_priority(self):
        budget = node.LiveBudget(0)
        self.assertEqual(budget.advance(100, 4), (4, "run", 0))
        self.assertEqual(budget.advance(200, 15), (12, "run", 0))
        self.assertEqual(budget.skipped, 0)

    def test_gap_is_reported_once_and_counts_all_affected_batches(self):
        budget = node.LiveBudget(1600)
        self.assertEqual(budget.advance(0, 100)[1], "run")
        self.assertEqual(budget.advance(100, 101.8)[1], "flush")
        for i in range(2, 17):
            self.assertEqual(budget.advance(100 * i, 101.8)[1:], ("skip", 0))
        self.assertEqual(budget.advance(1700, 101.8)[1:], ("resume", 1700))
        self.assertEqual(budget.gap_start, 100)
        self.assertEqual(budget.advance(1800, 101.8)[1:], ("run", 0))
        self.assertEqual(budget.skipped, 0)

    def test_budget_has_separate_clock_for_each_room(self):
        a, b = node.LiveBudget(1600), node.LiveBudget(1600)
        a.advance(0, 0)
        self.assertEqual(a.advance(100, 10)[1], "flush")
        self.assertEqual(b.advance(100, 10)[1], "run")
        for i in range(2, 50):
            self.assertEqual(a.advance(100 * i, 10)[1], "skip")
        self.assertEqual(a.advance(5000, 10)[1:], ("resume", 5000))
        self.assertEqual(b.skipped, 0)

    def test_long_word_distance_matches_reference(self):
        rng = random.Random(1600)
        for n in (0, 1, 15, 63, 64, 65, 185):
            a = rng.choices(["три", "два", "один"], k=n)
            for m in (0, 5, 64, 120):
                b = rng.choices(["три", "пять", "два", "один"], k=m)
                self.assertEqual(scores.distance(a, b), scores.errors(a, b)[0])
        self.assertEqual(scores.distance(["слово"] * 1800, ["слово"] * 1500), 300)

    def test_long_report_counts_missing_and_late_results(self):
        with tempfile.TemporaryDirectory() as work:
            corpus = Path(work)
            (corpus / "references.txt").write_text("раз два\n" * 250, encoding="utf-8")
            (corpus / "onsets.json").write_text(json.dumps([0] * 250))
            progress = [
                "rooms=250 ready=250 busy=0",
                "interval_s=30 alive=250 depth_ms=600 responses=250 on_time=249 p95_us=600000 max_us=3200000 late_ticks=3 missed=3 wall_ms=29940",
                "source_packets=124750 missed_ticks=3 peak_lateness_ms=60",
                "coalesced=2 gap_over_150ms=0 worst_gap_ms=30",
                "updates=250 update_within3s=249 update_p95_us=600000 update_max_us=3200000",
                "draws=250 timely=249 ui_p95_us=610000 ui_max_us=3400000",
                "live_gaps=1 skipped_ms=700 elapsed_ms=34000 peak_frames=30 queue_full=0",
            ]
            for i in range(250):
                with (corpus / f"{i}.pcm").open("wb") as file:
                    file.truncate(1500 * 1920)
                final = "раз два" if i else ""
                progress.extend(
                    [
                        f"playlist={i} audio_ticks=1500 total_ticks=1500 files=[{i}]",
                        f'room={i} state=ready clip={i} first_us=500000 final="раз два"',
                        f'cutoff_room={i} final="{final}"',
                        f"missing_room={i} gap_ms={0 if i else 700}",
                        f"room={i} frame_us=600000 lines=1",
                    ]
                )
                if i:
                    progress.append(f"panel={i} phrase_us=0 drawn_us=600000")
            report = scores.continuous_report("\n".join(progress), corpus)
            self.assertEqual(report["words"], 500)
            self.assertEqual(report["source"]["missed_ms_per_room"], 60)
            self.assertEqual(report["draws"]["coalesced"], 2)
            with self.assertRaises(ValueError):
                scores.continuous_report(
                    "\n".join(progress).replace("124750", "124749"), corpus
                )
            self.assertEqual(report["errors"], 2)
            self.assertAlmostEqual(report["wer"], 0.4)
            self.assertEqual(report["wer_after_drain"], 0)
            self.assertEqual(report["clip_starts"]["missing"], 1)
            for key in ("continuity", "full_load", "all_updates"):
                self.assertFalse(report["targets"][key])
            with self.assertRaises(ValueError):
                scores.continuous_report("\n".join(progress[:-2]), corpus)

    def test_private_socket_or_mtls(self):
        with tempfile.TemporaryDirectory() as work:
            args = SimpleNamespace(
                socket=Path(work) / "asr", listen=None, ca=None, cert=None, key=None
            )
            self.assertIsNone(node.tls_address(args))
            args.socket.touch()
            with self.assertRaises(ValueError):
                node.tls_address(args)
            args.listen = "127.0.0.1:4500"
            with self.assertRaises(ValueError):
                node.tls_address(args)

    def test_batch_exception_releases_each_pending_microphone(self):
        futures = [Future() for _ in range(3)]
        futures[0].set_result("ok")
        node.Batch.fail(
            [(None, None, False, f) for f in futures], ValueError("inference")
        )
        self.assertEqual(futures[0].result(timeout=0), "ok")
        for f in futures[1:]:
            with self.assertRaises(ValueError):
                f.result(timeout=0)

    def test_slow_final_and_missing_frame_are_not_counted_as_success(self):
        with tempfile.TemporaryDirectory() as work:
            corpus = Path(work)
            (corpus / "references.txt").write_text(
                "раз два\nтри четыре\n", encoding="utf8"
            )
            (corpus / "onsets.json").write_text(json.dumps([1000, 0]))
            log = corpus / "test.log"
            log.write_text(
                """rooms=2 ready=2 busy=0
room=0 state=ready clip=0 first_us=3000000 final="раз два"
room=1 state=ready clip=1 first_us=3200000 final="три четыре"
cutoff_room=1 final=""
cutoff_room=0 final="раз два"
room=1 frame_us=0 lines=0
room=0 frame_us=4000000 lines=1
peak_frames=100 last_final_ms=20100 elapsed_ms=20500 late_sender_ticks=1
queue_full=0 gap_over_150ms=0 worst_gap_ms=10
updates=5 update_within3s=4 update_p95_us=3100000 update_max_us=3100000
""",
                encoding="utf8",
            )
            result = scores.summarize(log, corpus)
            self.assertEqual(result["wer"], 0)
            self.assertEqual(result["cutoff"]["wer"], 50)
            self.assertEqual(result["frame_from_vad"]["within_3s"], 1)
            self.assertEqual(result["frame_from_vad"]["missing"], 1)
            self.assertFalse(any(result["targets"].values()))

    @unittest.skipUnless(
        os.getenv("TAYGA_TEST_BATCH_MODEL"), "optional local GigaAM export"
    )
    def test_variable_packets_match_per_mic_features(self):
        import torch

        torch.set_num_threads(1)
        adapter = load("tayga-captions.py")
        _, _, models = adapter.load(Path(os.environ["TAYGA_TEST_BATCH_MODEL"]))
        reference = [models.asr_stream() for _ in range(3)]
        streams = [models.asr_stream() for _ in reference]
        rng = torch.Generator().manual_seed(411)
        with torch.inference_mode():
            for sizes in [(5632, 5632, 512), (5120, 1024, 5120), (0, 0, 0)]:
                wave = [torch.randn(n, generator=rng) for n in sizes]
                packets = [
                    (stream, x, len(x) == 0, None)
                    for stream, x in zip(streams, wave, strict=True)
                ]
                results = node.packet_features(packets, torch)
                for i, (features, state, final, _) in enumerate(results):
                    expected = reference[i]._packet_features(wave[i])
                    torch.testing.assert_close(features, expected, rtol=2e-5, atol=1e-5)
                    self.assertIs(state, streams[i].encoder_state)
                    self.assertEqual(final, len(wave[i]) == 0)
                    self.assertEqual(streams[i]._samples, reference[i]._samples)
                    torch.testing.assert_close(streams[i]._wave, reference[i]._wave)

            # Gomon sends 11 windows on the first step, then 10. For
            # every possible short tail the fused final must fit in one
            # encoder invocation and contain every original mel frame.
            for windows in range(1, 10):
                mic = models.asr_stream()
                original = models.asr_stream()
                processed, reference_frames = [], []
                for n, final in [(5632, False), (5120, False), (windows * 512, True)]:
                    wave = torch.randn(n, generator=rng)
                    ((features, state, _, _),) = node.packet_features(
                        [(mic, wave, final, None)], torch
                    )
                    expected = original._packet_features(wave)
                    ready, count = state.take_ready(features, 32, final, axis=2)
                    processed.append(ready)
                    if final:
                        self.assertLessEqual(count, 32)
                    else:
                        self.assertEqual(count, 32)
                    reference_frames.append(expected)
                torch.testing.assert_close(
                    torch.cat(processed, 2),
                    torch.cat(reference_frames, 2),
                    rtol=2e-5,
                    atol=1e-5,
                )


if __name__ == "__main__":
    unittest.main()
