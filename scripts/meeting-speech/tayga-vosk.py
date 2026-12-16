#!/usr/bin/python3 -I
# SPDX-License-Identifier: Apache-2.0
"""Local ASR adapter. Read PCM S16LE, mono, 48 kHz. Return timed words."""
import ctypes as c
import json
import os
from pathlib import Path
import sys


def load_engine():
    # Keep the native library alongside this administrator-owned script.
    # Loading a model through Vosk's C API never consults a model registry.
    filename = "libvosk.dyld" if sys.platform == "darwin" else "libvosk.so"
    lib = c.CDLL(str(Path(__file__).resolve().parent / "vosk" / filename))
    ptr, text, integer = c.c_void_p, c.c_char_p, c.c_int
    for name, result, args in (
        ("set_log_level", None, [integer]),
        ("model_new", ptr, [text]),
        ("model_free", None, [ptr]),
        ("recognizer_new", ptr, [ptr, c.c_float]),
        ("recognizer_free", None, [ptr]),
        ("recognizer_set_words", None, [ptr, integer]),
        ("recognizer_accept_waveform", integer, [ptr, text, integer]),
        ("recognizer_result", text, [ptr]),
        ("recognizer_final_result", text, [ptr]),
    ):
        fn = getattr(lib, "vosk_" + name)
        fn.restype = result
        fn.argtypes = args
    lib.vosk_set_log_level(-1)
    return lib


def recognize(lib, rec):
    lib.vosk_recognizer_set_words(rec, 1)
    words = []
    while True:
        pcm = sys.stdin.buffer.read(9600)
        if not pcm:
            break
        if len(pcm) % 2:
            raise ValueError("incomplete sample")
        state = lib.vosk_recognizer_accept_waveform(rec, pcm, len(pcm))
        if state < 0:
            raise RuntimeError("recognizer error")
        if state:
            words.extend(json.loads(lib.vosk_recognizer_result(rec)).get("result", []))
    words.extend(json.loads(lib.vosk_recognizer_final_result(rec)).get("result", []))
    json.dump(words, sys.stdout, ensure_ascii=True, allow_nan=False)


def main():
    if len(sys.argv) != 2 or not Path(sys.argv[1]).is_absolute():
        raise ValueError("expected absolute local model directory")
    lib = load_engine()
    model = lib.vosk_model_new(os.fsencode(sys.argv[1]))
    if not model:
        raise RuntimeError("model unavailable")
    try:
        rec = lib.vosk_recognizer_new(model, 48000)
        if not rec:
            raise RuntimeError("recognizer unavailable")
        try:
            recognize(lib, rec)
        finally:
            lib.vosk_recognizer_free(rec)
    finally:
        lib.vosk_model_free(model)


if __name__ == "__main__":
    main()
