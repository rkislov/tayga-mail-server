#!/usr/bin/python3 -I
# SPDX-License-Identifier: Apache-2.0
"""Offline, single-room streaming worker. No microphone, network or file output."""
import ctypes as c
import importlib.util
import json
import os
from pathlib import Path
import sys
import unicodedata

import ctranslate2
import sentencepiece

LANGUAGES = ("ru", "en", "zh", "ar")
BATCH = 1 + 4800 * 2  # requested languages, then 100 ms of 48 kHz mono S16LE


def vosk():
    helper = Path(__file__).resolve().with_name("tayga-vosk.py")
    spec = importlib.util.spec_from_file_location("local_vosk", helper)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    lib = module.load_engine()
    lib.vosk_recognizer_partial_result.restype = c.c_char_p
    lib.vosk_recognizer_partial_result.argtypes = [c.c_void_p]
    return lib


def clean(text):
    return " ".join("".join(ch if unicodedata.category(ch) not in ("Cc", "Cf")
                            else " " for ch in text).split())[-320:]


class Pair:
    def __init__(self, base, src, dst):
        root = base / (src + "_" + dst)
        data = json.loads((root / "metadata.json").read_text(encoding="utf-8"))
        if data.get("from_code") != src or data.get("to_code") != dst:
            raise ValueError("wrong language pair")
        self.sp = sentencepiece.SentencePieceProcessor(
            model_file=str(root / "sentencepiece.model"))
        self.model = ctranslate2.Translator(str(root / "model"), device="cpu",
                                           inter_threads=1, intra_threads=2)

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


def stream(lib, rec, translator):
    print("ready", flush=True)
    previous = ("", 0)
    while True:
        packet = sys.stdin.buffer.read(BATCH)
        if not packet:
            return
        if len(packet) != BATCH or not 1 <= packet[0] <= 15:
            raise ValueError("invalid PCM batch")
        final = lib.vosk_recognizer_accept_waveform(rec, packet[1:], BATCH - 1)
        if final < 0:
            raise RuntimeError("speech engine unavailable")
        if final:
            text = json.loads(lib.vosk_recognizer_result(rec)).get("text", "")
        else:
            text = json.loads(lib.vosk_recognizer_partial_result(rec)).get("partial", "")
        text = clean(text)
        result = {}
        if text and (final or (text, packet[0]) != previous):
            result = {"lines": translator.lines(text, packet[0], final), "final": bool(final)}
        previous = ("", 0) if final else (text, packet[0])
        print(json.dumps(result, ensure_ascii=True, separators=(",", ":")), flush=True)


def main():
    if len(sys.argv) != 4 or sys.argv[3] not in LANGUAGES:
        raise ValueError("expected speech model, translation directory, language")
    if not all(Path(p).is_absolute() for p in sys.argv[1:3]):
        raise ValueError("absolute paths required")
    lib = vosk()
    trans = Translator(Path(sys.argv[2]), sys.argv[3])
    model = lib.vosk_model_new(os.fsencode(sys.argv[1]))
    if not model:
        raise RuntimeError("model unavailable")
    try:
        rec = lib.vosk_recognizer_new(model, 48000)
        if not rec:
            raise RuntimeError("recognizer unavailable")
        try:
            stream(lib, rec, trans)
        finally:
            lib.vosk_recognizer_free(rec)
    finally:
        lib.vosk_model_free(model)


if __name__ == "__main__":
    main()
