#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Exercise the speech frontend, GigaAM exporter and INT8 runtime without weights."""
import runpy
import tempfile
from pathlib import Path

import numpy as np
import onnx
import onnxruntime as ort
import torch
from gigaam.preprocess import FeatureExtractor
from gigaam.utils import onnx_converter


def main():
    torch.set_num_threads(1)
    torch.manual_seed(41)
    frontend = FeatureExtractor(sample_rate=16000, features=40)
    audio = torch.randn(1, 1600)
    features, lengths = frontend(audio, torch.tensor([audio.size(1)]))
    if features.shape != (1, 40, 11) or lengths.item() != 11:
        raise RuntimeError("unexpected MelSpectrogram output")
    inputs = features.transpose(1, 2).contiguous()
    projection = torch.nn.Linear(40, 8, bias=False).eval()
    expected = projection(inputs).detach().numpy()
    with tempfile.TemporaryDirectory() as work:
        source = Path(work) / "projection.onnx"
        quantized = Path(work) / "projection-int8.onnx"
        onnx_converter(
            "projection", projection, work, inputs=(inputs,),
            input_names=["features"], output_names=["output"],
        )
        onnx.checker.check_model(str(source))
        fp32 = ort.InferenceSession(str(source), providers=["CPUExecutionProvider"])
        original, = fp32.run(None, {"features": inputs.numpy()})
        np.testing.assert_allclose(original, expected, rtol=1e-5, atol=1e-5, equal_nan=False)
        prepare = runpy.run_path(str(Path(__file__).with_name("prepare-gigaam.py")))
        prepare["quantize_stream_step"](source, quantized)
        onnx.checker.check_model(str(quantized))
        graph = onnx.load(quantized).graph
        weights = {item.name: item.data_type for item in graph.initializer}
        products = [n for n in graph.node if n.op_type == "MatMulInteger"]
        if not products or any(weights.get(n.input[1]) != onnx.TensorProto.UINT8 for n in products):
            raise RuntimeError("expected unsigned 8-bit projection weights")
        runtime = ort.InferenceSession(str(quantized), providers=["CPUExecutionProvider"])
        output, = runtime.run(None, {"features": inputs.numpy()})
        np.testing.assert_allclose(output, expected, rtol=0.03, atol=0.1, equal_nan=False)
    print("GigaAM feature extraction, ONNX export and INT8 inference OK")


if __name__ == "__main__":
    main()
