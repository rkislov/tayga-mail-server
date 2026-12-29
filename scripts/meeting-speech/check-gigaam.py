#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Exercise the speech frontend, GigaAM exporter and INT8 runtime without weights."""
import tempfile
from pathlib import Path

import numpy as np
import onnx
import onnxruntime as ort
import torch
from gigaam.preprocess import FeatureExtractor
from gigaam.utils import onnx_converter
from onnxruntime.quantization import QuantType, quantize_dynamic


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
        quantize_dynamic(
            str(source), str(quantized), op_types_to_quantize=["MatMul"],
            weight_type=QuantType.QInt8,
        )
        onnx.checker.check_model(str(quantized))
        if not any(n.op_type == "MatMulInteger" for n in onnx.load(quantized).graph.node):
            raise RuntimeError("projection was not quantized")
        runtime = ort.InferenceSession(str(quantized), providers=["CPUExecutionProvider"])
        output, = runtime.run(None, {"features": inputs.numpy()})
        np.testing.assert_allclose(output, expected, rtol=0.03, atol=0.1, equal_nan=False)
    print("GigaAM feature extraction, ONNX export and INT8 inference OK")


if __name__ == "__main__":
    main()
