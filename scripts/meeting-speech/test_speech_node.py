# SPDX-License-Identifier: Apache-2.0
"""Tests for local batched recognition. No audio leaves the process."""

import importlib.util
import json
import os
import tempfile
import unittest
from concurrent.futures import Future
from pathlib import Path
from types import SimpleNamespace


def load(filename):
    spec = importlib.util.spec_from_file_location(
        "unit", Path(__file__).with_name(filename)
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


node = load("tayga-speech-node.py")
scores = load("check-ru-speech.py")


class NodeTest(unittest.TestCase):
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


if __name__ == "__main__":
    unittest.main()
