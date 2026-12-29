#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Build a self-contained, offline Gomon ASR model directory from pinned inputs."""
import argparse
import hashlib
import json
import importlib.util
import shutil
import tempfile
from pathlib import Path

CHECKSUMS = {
    'v4_rnnt.ckpt': '3b44d3f09af3619e5a36efa86debc2807158e077457d41f683b9155ca7bd5f19',
    'v4_rnnt_e2e_tokenizer.model': 'f547bcb38e071694ef1ddb25d9d40c86b4ab88cd0b16ab9fd52f27dd52c48e39',
    'v4_rnnt_raw_tokenizer.model': 'dcbe2598d1b374065091832970593a06065d498a43fbb1787de73e180d0556bc',
}

def quantize_stream_step(source, destination):
    from onnxruntime.quantization import quantize_dynamic, QuantType

    # Models may be exported on ARM and deployed on x86. With signed weights
    # AVX2 can saturate intermediate 16-bit sums before MatMul accumulation.
    quantize_dynamic(
        str(source), str(destination), op_types_to_quantize=['MatMul'],
        weight_type=QuantType.QUInt8,
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('gomon', type=Path)
    parser.add_argument('weights', type=Path)
    parser.add_argument('dest', type=Path)
    parser.add_argument('--shared-mic', action='store_true', help='also install Gomon CAM++ for anonymous speaker grouping')
    parser.add_argument('--batch', action='store_true', help='export dynamic batch axes for the speech node')
    parser.add_argument('--apple', action='store_true', help='also export MLX weights for Apple Silicon, implies --batch')
    args = parser.parse_args()
    args.batch = args.batch or args.apple
    if args.dest.exists():
        parser.error('choose a new destination')
    worker = args.gomon / 'workers/media-processing/live_worker.py'
    if hashlib.sha256(worker.read_bytes()).hexdigest() != '458f09fec3c4b30000cc0d01019e1e1c215ca5a3da6452596b05bb38e086c0e3':
        parser.error('unexpected Gomon worker revision')
    cam = '3dspeaker_speech_campplus_sv_zh_en_16k-common_advanced.onnx'
    if args.shared_mic:
        CHECKSUMS[cam] = '53cab20ba8f2eb2f6e2d89ecc18e88ef3222169b61b4419cbc13666744a4574b'
        diar = worker.parent / 'diar/models.py'
        if hashlib.sha256(diar.read_bytes()).hexdigest() != 'b743447a356f94060c836f242181861e8119d1b32a2513d9e53dd93de9c9c0f9':
            parser.error('unexpected Gomon speaker model loader')
    for name, digest in CHECKSUMS.items():
        with (args.weights / name).open('rb') as f:
            if hashlib.file_digest(f, 'sha256').hexdigest() != digest:
                parser.error('invalid checkpoint or tokenizer: ' + name)
    import gigaam
    import torch
    torch.set_num_threads(3)
    silero = Path(importlib.util.find_spec('silero_vad').origin).parent / 'data/silero_vad.onnx'
    with tempfile.TemporaryDirectory(dir=args.dest.parent) as tmp:
        dst = Path(tmp) / 'asr'
        model = gigaam.load_model('v4_rnnt', streaming=True, future_context_ms=320,
                                  device='cpu', download_root=str(args.weights.resolve()))
        if args.apple:
            import numpy as np
            core = model.model.encoder.encoder
            arrays = {name: tensor.detach().cpu().numpy().astype(np.float16)
                      for name, tensor in core.state_dict().items() if 'rope_bank' not in name}
            for i, stack in enumerate(core.encoders):
                projection = stack.proj
                arrays[f'encoders.{i}.proj.weight'] = (
                    projection.weight.detach().float().cpu().numpy() * projection.weight_scale
                ).astype(np.float16)
            np.savez(Path(tmp)/'apple.npz', **arrays)
            del arrays
        if args.batch:
            # Switch used by the pinned GigaAM streaming ONNX exporter.
            model.model.encoder._triton_batch = True
        model.to_onnx(str(dst))
        if args.apple:
            (Path(tmp)/'apple.npz').rename(dst/'apple.npz')
        if not (dst / 'streaming.json').is_file():
            raise ValueError('incomplete GigaAM streaming export')
        # Both call paths are streaming. Avoid a second 900 MB encoder in
        # each room and quantize only the matrix products in the stream step.
        manifest = json.loads((dst / 'streaming.json').read_text())
        if args.batch and not manifest.get('batched'):
            raise RuntimeError('missing dynamic batch axes')
        (dst / manifest.pop('whole')['file']).unlink()
        for meta in dst.glob('*streaming.json'):
            meta.write_text(json.dumps(manifest))
        step = dst / (manifest['model_name'] + '_stream_step.onnx')
        temp = dst / 'step-int8.onnx'
        quantize_stream_step(step, temp)
        temp.replace(step)
        if args.shared_mic:
            shutil.copyfile(diar, dst / 'speaker_models.py')
            shutil.copyfile(args.weights / cam, dst / cam)
        shutil.copyfile(worker, dst / 'live_worker.py')
        shutil.copyfile(silero, dst / 'silero_vad.onnx')
        shutil.copyfile(args.gomon / 'LICENSE', dst / 'LICENSE.gomon')
        dst.rename(args.dest)

if __name__ == '__main__':
    main()
