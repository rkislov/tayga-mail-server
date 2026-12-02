# Tayga SIP prompts

Tayga wrote the scripts and generated 8 kHz mono PCM WAV clips from open speech models. The runtime embeds the recordings. The speaking clock assembles the local date, weekday, and time to the second from indexed raw PCM clips at the same sample rate.

- Russian female and male: [tiny-voca-ru](https://huggingface.co/egnch/tiny-voca-ru), Apache-2.0. Speakers F and M.
- English female: [Piper en_US-ljspeech-medium](https://huggingface.co/rhasspy/piper-voices/blob/main/en/en_US/ljspeech/medium/MODEL_CARD), trained by Bryce Beattie on public-domain LJ Speech.
- English male: [Piper en_US-joe-medium](https://huggingface.co/rhasspy/piper-voices/blob/main/en/en_US/joe/medium/MODEL_CARD), based on CC0 recordings.

The recordings were synthesized offline, band-limited for telephone speech and normalized before conversion to WAV.

The IVR announces the two languages in order. Separate callback digit clips cover `0–9`, `*` and `#` in each language and voice.
