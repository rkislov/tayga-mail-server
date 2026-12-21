# SPDX-License-Identifier: Apache-2.0
"""Queue tests. Neither native models nor network are needed."""
import importlib.util
import os
import sys
import unittest
from concurrent.futures import Future
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("captions", Path(__file__).with_name("tayga-captions.py"))
captions = importlib.util.module_from_spec(spec)
with patch.dict(sys.modules, {"ctranslate2": object(), "sentencepiece": object()}):
    spec.loader.exec_module(captions)


score_spec = importlib.util.spec_from_file_location("score", Path(__file__).with_name("check-ru-speech.py"))
score = importlib.util.module_from_spec(score_spec)
score_spec.loader.exec_module(score)


class RussianWordErrorTest(unittest.TestCase):
    def test_normalization(self):
        self.assertEqual(score.words("Отчёт, 12! Сло́во-проверка"), ["отчет", "12", "слово", "проверка"])

    def test_edits(self):
        self.assertEqual(score.errors(["один", "два"], []), (2, 0, 2, 0))
        self.assertEqual(score.errors(["один"], ["два"]), (1, 1, 0, 0))
        self.assertEqual(score.errors(["один"], ["один", "два"]), (1, 0, 0, 1))
        self.assertEqual(score.errors(["один"], ["один"]), (0, 0, 0, 0))


class ComputeTypeTest(unittest.TestCase):
    def test_allowed_modes(self):
        with patch.dict(os.environ, {}, clear=True):
            self.assertEqual(captions.compute_type(), "default")
            for mode in ("default", "float32"):
                os.environ["TAYGA_CAPTION_COMPUTE_TYPE"] = mode
                self.assertEqual(captions.compute_type(), mode)
            for mode in ("", "auto", "float16", "float32 "):
                os.environ["TAYGA_CAPTION_COMPUTE_TYPE"] = mode
                with self.assertRaises(ValueError):
                    captions.compute_type()


class QueueTest(unittest.TestCase):
    source = "ru"
    lines = None  # The executor is advanced manually without a model.

    def setUp(self):
        self.live = captions.LiveTranslation(self, self)

    def submit(self, fn, value, mask, final):
        self.output = Future()
        self.value = (value, mask, final)
        return self.output

    def test_discontinuity_discards_partial_but_retains_accepted_final(self):
        step = self.live.advance
        step("черновик", 3, False, 100)
        partial = self.output
        self.assertTrue(partial.set_running_or_notify_cancel())
        step("первое", 3, True, 100)
        step("второе", 3, False, 300)
        self.live.discontinuity()
        partial.set_result({"en": "obsolete"})
        self.assertEqual(step("", 3, False), {})
        self.assertEqual(self.value, ("первое", 2, True))
        self.output.set_result({"en": "first"})
        self.assertEqual(step("", 3, False), {"lines": {"en": "first"}, "ms": 100, "final": True})
        self.assertIsNone(self.live.active)
        self.assertFalse(self.live.pending)

    def test_room_gap_closes_the_recognizer_and_keeps_final_translation(self):
        created = []

        def phrase(start, end, text, final):
            return SimpleNamespace(start_ms=start, end_ms=end, text=text, final=final)

        class Track:
            stream = None

            def __init__(self, models, settings):
                created.append(self)

            def feed(self, chunk, ms):
                return []

            def close(self):
                return [phrase(100, 200, "готово", True)]

        module = SimpleNamespace(TrackASR=Track, Phrase=phrase)
        # No model or numpy operations are needed with a fake track.
        with patch.dict(sys.modules, {"numpy": SimpleNamespace(zeros=lambda *a, **k: [], float32=None)}):
            room = captions.room_stream(module, None, SimpleNamespace(voice=None), self, self)
            next(room)
            room.send((3, 100, {"mic": []}))
            self.assertEqual(room.send((3, 200, None)), [
                {"lines": {"ru": "готово"}, "ms": 100, "speaker": "mic", "final": True}])
            self.output.set_result({"en": "done"})
            self.assertEqual(room.send((3, 1800, {"mic": []})), [
                {"lines": {"en": "done"}, "ms": 100, "speaker": "mic", "final": True}])
            self.assertEqual(len(created), 2)

    def test_interim_coalescing_and_final_order(self):
        step = self.live.advance
        self.assertEqual(step("one", 3, False), {"lines": {"ru": "one"}, "final": False})
        step("two", 3, False)
        step("three", 3, False)
        self.output.set_result({"en": "1"})
        self.assertEqual(step("first end", 3, True), {"lines": {"ru": "first end"}, "final": True})
        self.assertEqual(step("", 3, False), {"lines": {"en": "1"}, "final": False})
        self.assertEqual(self.value, ("first end", 2, True))
        step("second", 3, False)
        step("second end", 3, True)
        self.output.set_result({"en": "first"})
        self.assertEqual(step("", 3, False), {"lines": {"en": "first"}, "final": True})
        self.assertEqual(self.value, ("second end", 2, True))
        self.output.set_result({"en": "second"})
        self.assertEqual(step("", 3, False), {"lines": {"en": "second"}, "final": True})

    def test_cancelled_languages_discard_pending_and_late_results(self):
        step = self.live.advance
        self.assertEqual(step("a", 6, False), {})
        step("b", 6, True)
        step("", 4, False)
        self.output.set_result({"en": "late", "zh": "a"})
        self.assertEqual(step("", 6, False), {"lines": {"zh": "a"}, "final": False})
        self.assertEqual(self.value, ("b", 4, True))

    def test_backlog_and_stall(self):
        step = self.live.advance
        for i in range(5):
            step(str(i), 2, True)
        with self.assertRaises(RuntimeError):
            step("too many", 2, True)
        self.live.started -= 6
        with self.assertRaises(TimeoutError):
            step("", 2, False)


if __name__ == "__main__":
    unittest.main()
