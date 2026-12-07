#!/usr/bin/env python3
"""Render three original music loops as 8 kHz mono PCM WAV for SIP."""
import array
import math
from pathlib import Path
import sys
import wave

RATE = 8000
TRACKS = {
    "morning": (80, [(48, 55, 59, 64), (45, 52, 55, 60), (41, 53, 57, 60), (43, 55, 57, 62)],
                [2, 3, 1, 2, 3, 2, 1, 3], 0.13),
    "canopy": (72, [(50, 57, 60, 65), (46, 53, 57, 62), (41, 53, 55, 60), (48, 55, 58, 64)],
               [1, 2, 3, 2, 1, 2, 1, 3], 0.09),
    "shore": (84, [(43, 55, 59, 62), (47, 54, 57, 62), (40, 52, 55, 59), (48, 55, 57, 64)],
              [2, 1, 3, 2, 1, 3, 1, 2], 0.16),
}


def note(samples, start, duration, pitch, volume, shimmer, pad=False):
    frequency = 440 * 2 ** ((pitch - 69) / 12)
    start_frame = round(start * RATE)
    for i in range(round(duration * RATE)):
        elapsed = i / RATE
        attack = 0.42 if pad else 0.025
        tail = max(0, min(1, (duration - elapsed) / (0.65 if pad else 0.26)))
        envelope = min(1, elapsed / attack) * tail
        if not pad:
            envelope *= math.exp(-3.1 * elapsed / duration)
        phase = math.tau * frequency * elapsed
        signal = math.sin(phase) + shimmer * math.sin(phase * 2.003) + 0.045 * math.sin(phase * 3)
        samples[(start_frame + i) % len(samples)] += volume * envelope * signal


def render(destination, bpm, chords, pattern, shimmer):
    beat = 60 / bpm
    samples = [0.0] * round(16 * beat * RATE)
    for bar, chord in enumerate(chords):
        start = bar * 4 * beat
        for pitch in chord[:3]:
            note(samples, start - 0.1, 4.8 * beat, pitch, 0.17, 0.04, pad=True)
        for index, degree in enumerate(pattern):
            step = start + index * beat / 2
            note(samples, step, beat * 1.55, chord[degree], 0.44 if index % 2 == 0 else 0.30, shimmer)
            note(samples, step + beat * 0.72, beat * 0.92, chord[degree], 0.067, shimmer)
    level = 5750 / max(abs(value) for value in samples)
    pcm = array.array("h", (round(value * level) for value in samples))
    if sys.byteorder != "little":
        pcm.byteswap()
    with wave.open(str(destination), "wb") as stream:
        stream.setparams((1, 2, RATE, 0, "NONE", "not compressed"))
        stream.writeframes(pcm.tobytes())


if __name__ == "__main__":
    root = Path(__file__).resolve().parents[1] / "internal/sipserver/hold_music"
    for name, score in TRACKS.items():
        render(root / f"{name}.wav", *score)
