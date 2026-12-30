#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Static cointegrated/rubert-tiny2 @ e8ed3b0c8bbf4fb6984c3de043bf7d2f4e5969ae.
No hub, remote code or torch. Inputs are padded WordPiece sequences including CLS and SEP.
Output is final hidden state at index zero, before pooler, without L2 normalization.
"""
from pathlib import Path
import argparse
import hashlib
import json
import numpy as np
from safetensors.numpy import load_file
import onnx
from onnx import helper as h, numpy_helper as nh, TensorProto as T

DIGESTS = {
    'model.safetensors': '26ebb6db2a68593c54c74902d7a74f332da66297693f965cc9f1b0af4abf3894',
    'config.json': 'adee8b3e344bcb8379f44d0b3577c267d52881341e05d973c43e49974778dfff',
    'tokenizer.json': '45cc9f974145661db6bc020795839d1dc371adc19a9c78b910393209b4fe5efc',
    'tokenizer_config.json': '74aab51b71a8d116c035464df96c600770f9844696b8965e397b2b1649010686',
    'vocab.txt': 'f056a69b097422652053bf87565c35543e5d81540ca4b7dddd28de4157a969e0',
}


def export(root):
    for name, digest in DIGESTS.items():
        with (root / name).open("rb") as f:
            if hashlib.file_digest(f, "sha256").hexdigest() != digest:
                raise ValueError("SHA-256 mismatch " + name)
    cfg = json.loads((root / "config.json").read_text())
    width, heads = cfg["hidden_size"], cfg["num_attention_heads"]
    depth = width // heads
    w = load_file(str(root / "model.safetensors"))
    nodes, weights = [], []

    def const(name, val, dtype=np.float32):
        weights.append(nh.from_array(np.asarray(val, dtype=dtype), name))
        return name

    def node(op, *args, name=None, **attrs):
        name = name or "n" + str(len(nodes))
        nodes.append(h.make_node(op, list(args), [name], name=name, **attrs))
        return name

    def norm(x, k):
        scale = const(k + ".weight", w[k + ".weight"])
        bias = const(k + ".bias", w[k + ".bias"])
        return node("LayerNormalization", x, scale, bias, axis=-1, epsilon=cfg["layer_norm_eps"])

    def dense(x, k):
        weight = const(k + ".weight.T", w[k + ".weight"].T.copy())
        bias = const(k + ".bias", w[k + ".bias"])
        return node("Add", node("MatMul", x, weight), bias)

    def gelu(x):
        scaled = node("Mul", x, "half")
        erf = node("Erf", node("Div", x, "sqrt2"))
        return node("Mul", scaled, node("Add", "one", erf))

    for k, n in [("half", .5), ("one", 1.), ("sqrt2", np.sqrt(2.)),
                 ("sqrt_head", np.sqrt(depth)), ("sentinel", -1e4)]:
        const(k, n)
    for k, n in [("zero", 0), ("axis1", 1), ("mh", [0, 0, heads, depth]),
                 ("hidden", [0, 0, width]), ("mask_axes", [1, 2])]:
        const(k, n, np.int64)
    shape = node("Shape", "input_ids")
    seq = node("Gather", shape, "axis1", axis=0)
    pos = node("Range", "zero", seq, "axis1")
    prefix = "bert.embeddings."
    x = node("Gather", const("words", w[prefix + "word_embeddings.weight"]), "input_ids", axis=0)
    x = node("Add", x, const("type0", w[prefix + "token_type_embeddings.weight"][0]))
    positions = const("positions", w[prefix + "position_embeddings.weight"])
    x = node("Add", x, node("Gather", positions, pos, axis=0))
    x = norm(x, prefix + "LayerNorm")
    pad = node("Sub", "one", node("Cast", "attention_mask", to=T.FLOAT))
    mask = node("Unsqueeze", node("Mul", pad, "sentinel"), "mask_axes")
    for i in range(cfg["num_hidden_layers"]):
        k = f"bert.encoder.layer.{i}."
        q, key, v = [
            node("Transpose", node("Reshape", dense(x, k + "attention.self." + name), "mh"), perm=axes)
            for name, axes in [("query", [0, 2, 1, 3]), ("key", [0, 2, 3, 1]), ("value", [0, 2, 1, 3])]
        ]
        scores = node("Add", node("Div", node("MatMul", q, key), "sqrt_head"), mask)
        value = node("MatMul", node("Softmax", scores, axis=-1), v)
        value = node("Reshape", node("Transpose", value, perm=[0, 2, 1, 3]), "hidden")
        att = norm(node("Add", dense(value, k + "attention.output.dense"), x), k + "attention.output.LayerNorm")
        ff = gelu(dense(att, k + "intermediate.dense"))
        x = norm(node("Add", dense(ff, k + "output.dense"), att), k + "output.LayerNorm")
    node("Gather", x, "zero", axis=1, name="cls")
    inputs = [h.make_tensor_value_info(n, T.INT64, ["batch", "sequence"]) for n in ("input_ids", "attention_mask")]
    output = h.make_tensor_value_info("cls", T.FLOAT, ["batch", width])
    graph = h.make_graph(nodes, "rubert-tiny2-cls", inputs, [output], initializer=weights)
    model = h.make_model(graph, opset_imports=[h.make_opsetid("", 17)], ir_version=9)
    onnx.checker.check_model(model)
    onnx.save_model(model, root / "model.onnx.tmp")
    (root / "model.onnx.tmp").replace(root / "model.onnx")
    with (root / "model.onnx").open("rb") as output_file:
        print("model.onnx", hashlib.file_digest(output_file, "sha256").hexdigest())


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    export(parser.parse_args().directory)
