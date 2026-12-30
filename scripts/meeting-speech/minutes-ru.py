#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Offline RuBERT-tiny2 classifier. Read a JSON array, return only class names."""
import json
from pathlib import Path
import re
import sys

import numpy as np
import onnxruntime as ort

LABELS = ("decision", "task", "other")
LIMIT = 96


def tokenize(row, vocab):
    # The Russian ASR and training samples both use lower-case words.
    tokens = [vocab["[CLS]"]]
    for word in re.findall(r"\w+|[^\w\s]", row.lower()):
        if len(tokens) >= LIMIT - 1:
            break
        pieces = []
        start = 0
        while start < len(word):
            end = min(len(word), start + 100)
            while end > start:
                piece = ("" if not start else "##") + word[start:end]
                if piece in vocab:
                    pieces.append(vocab[piece])
                    break
                end -= 1
            if end == start:
                pieces = [vocab["[UNK]"]]
                break
            start = end
        tokens.extend(pieces)
    return tokens[:LIMIT - 1] + [vocab["[SEP]"]]


def embed(root, rows):
    opts = ort.SessionOptions()
    opts.intra_op_num_threads = opts.inter_op_num_threads = 1
    opts.enable_cpu_mem_arena = False
    model = ort.InferenceSession(str(root / "model.onnx"), opts, providers=["CPUExecutionProvider"])
    with (root / "vocab.txt").open(encoding="utf-8") as f:
        vocab = {word.rstrip("\n"): index for index, word in enumerate(f)}
    tokens = [tokenize(row, vocab) for row in rows]
    order = sorted(range(len(tokens)), key=lambda i: len(tokens[i]))
    cls = np.empty((len(rows), 312), dtype=np.float32)
    for start in range(0, len(order), 16):
        batch = order[start:start + 16]
        ids = np.zeros((len(batch), len(tokens[batch[-1]])), dtype=np.int64)
        for j, index in enumerate(batch):
            ids[j, :len(tokens[index])] = tokens[index]
        output, = model.run(None, {"input_ids": ids, "attention_mask": (ids != 0).astype(np.int64)})
        cls[batch] = output
    if not np.isfinite(cls).all():
        raise ValueError("invalid embedding")
    return cls / np.maximum(np.linalg.norm(cls, axis=1, keepdims=True), 1e-8)


def fit(root, examples):
    # Linear ridge classifier fitted once on public, synthetic examples.
    # No training and no persistence of speech or embeddings at inference.
    pairs = [line.split("\t", 1) for line in examples.read_text(encoding="utf-8").splitlines()]
    x = embed(root, [row for label, row in pairs]).astype(np.float64)
    y = np.eye(len(LABELS))[[LABELS.index(label) for label, row in pairs]]
    y -= y.mean(axis=0)
    mean = x.mean(axis=0)
    x -= mean
    kernel = np.einsum("ik,jk->ij", x, x)
    alpha = np.linalg.solve(kernel + 0.1 * np.eye(len(x)), y)
    weights = np.einsum("ij,ik->jk", x, alpha)
    if not np.isfinite(weights).all():
        raise ValueError("invalid classifier")
    (root / "classifier.json").write_text(json.dumps([mean.tolist(), weights.tolist()]), encoding="utf-8")


def predict(root, rows):
    mean, weights = json.loads((root / "classifier.json").read_text(encoding="utf-8"))
    scores = np.einsum("ij,jk->ik", embed(root, rows) - np.array(mean), np.array(weights))
    if not np.isfinite(scores).all():
        raise ValueError("invalid scores")
    # Prefer leaving an ambiguous utterance unclassified.
    scores[:, LABELS.index("other")] += 0.12
    return [LABELS[int(i)] for i in np.argmax(scores, axis=1)]


def main():
    root = Path(__file__).resolve().parent
    if len(sys.argv) == 3 and sys.argv[1] == "--fit":
        fit(Path(sys.argv[2]), root / "minutes-ru.tsv")
        return
    if len(sys.argv) != 1:
        raise ValueError("invalid arguments")
    rows = json.loads(sys.stdin.buffer.read(4 * 1024 * 1024 + 1))
    if not isinstance(rows, list) or not 1 <= len(rows) <= 1024 or any(
            not isinstance(row, str) or not 1 <= len(row) <= 2048 for row in rows):
        raise ValueError("invalid input")
    print(json.dumps(predict(root, rows)))


if __name__ == "__main__":
    main()
