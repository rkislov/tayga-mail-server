# SPDX-License-Identifier: Apache-2.0
"""Optional Apple Silicon encoder for the pinned GigaAM-v4 RNNT 320 ms model.
Keep the Gomon VAD, GigaAM frontend and RNNT decoder. Cache projected keys
and gated values instead of reprojecting 32 history frames on each step.
"""

import mlx.core as mx
import numpy as np
import torch


def linear(x, weights, key):
    return mx.addmm(weights[key + ".bias"], x, weights[key + ".weight"].T)


def rms(x, weights, key):
    return mx.fast.rms_norm(x, weights[key + ".weight"], 1e-6)


def ff(x, weights, key):
    h = linear(x, weights, key + ".in_proj")
    return linear(h * mx.sigmoid(h), weights, key + ".out_proj")


def rope(x, start):
    return mx.fast.rope(x, 32, traditional=True, base=10000.0, scale=1.0, offset=start)


class Encoder:
    def __init__(self, path, base):
        self.base = base
        self.weights = mx.load(str(path))
        mx.eval(*self.weights.values())
        self.empty = []
        for i, count in enumerate([4, 11, 4]):
            d = 2 if i == 1 else 1
            self.empty.append(
                mx.zeros(
                    (1, count, 32 // d, 1024 if d == 2 else 1536), dtype=mx.float16
                )
            )
        self.step = self.compute

    def compute(self, x, history, past, length):
        weights = self.weights
        n = x.shape[0]
        new = []
        for i, count in enumerate((4, 11, 4)):
            fast = i == 1
            heads, steps = (16, 4) if fast else (12, 8)
            prev = 4 * steps
            stride = 8 // steps
            valid = mx.arange(steps)[None, :] * stride < length[:, None]
            col = mx.arange(prev + steps)[None, :] - prev
            row = mx.arange(steps)[:, None] - prev
            visible = (
                (col[None, :, :] >= row[None, :, :])
                & (col * stride >= -past[:, None])[:, None, :]
                & (col * stride < length[:, None])[:, None, :]
            )
            mask = mx.where(
                visible[:, None, :, :],
                mx.array(0, dtype=x.dtype),
                mx.array(-10000, dtype=x.dtype),
            )
            if fast:
                x = (x * (mx.arange(8)[None, :] < length[:, None])[:, :, None]).reshape(
                    n, steps, -1
                )
            original = x
            prefix = f"encoders.{i}."
            proj = weights[prefix + "proj.weight"]
            scales = weights[prefix + "residual_scales"]
            x = x @ proj.T
            skip = x * scales[0]
            x = x * weights[prefix + "input_scale"]
            cache = []
            for j in range(count):
                key = prefix + f"layers.{j}."
                start = x
                x = x + ff(x, weights, key + "feed_forward1")
                attn = key + "self_attn."
                q, k = mx.split(
                    linear(
                        rms(start, weights, attn + "in_norm"),
                        weights,
                        attn + "qk_in_proj",
                    ),
                    2,
                    -1,
                )
                v, gate, out = mx.split(linear(x, weights, attn + "vg_in_proj"), 3, -1)
                kv = mx.concatenate([k, v * mx.sigmoid(gate)], axis=-1)
                old = history[i][:, j]
                both = mx.concatenate([old[:, :, : heads * 64], kv], axis=1)
                keys, values = mx.split(both, 2, axis=-1)

                def split_heads(z, heads=heads):
                    return z.reshape(n, -1, heads, 32).transpose(0, 2, 1, 3)

                # Positions differ from the unpadded window by a common
                # shift, which cancels out in the rotary attention product.
                q = rope(split_heads(q), prev)
                keys = rope(split_heads(keys), 0)
                z = mx.fast.scaled_dot_product_attention(
                    q, keys, split_heads(values), scale=32**-0.5, mask=mask
                )
                z = z.transpose(0, 2, 1, 3).reshape(n, steps, -1)
                x = x + linear(z * mx.sigmoid(out), weights, attn + "out_proj")
                if not fast:
                    conv = key + "conv_module."
                    feat, gate = mx.split(linear(x, weights, conv + "in_proj"), 2, -1)
                    feat = feat * valid[:, :, None]
                    history_conv = mx.concatenate([old[:, :, 768:], feat], axis=1)
                    avg = (
                        visible.astype(mx.float32) @ history_conv.astype(mx.float32)
                    ) / mx.maximum(1, visible.sum(axis=-1, keepdims=True))
                    avg = avg.astype(x.dtype) * weights[conv + "weighted_mean.weights"]
                    buf = mx.pad(history_conv[:, -10:], [(0, 0), (0, 2), (0, 0)])
                    filt = weights[conv + "depthwise_conv.weight"][:, 0, :]
                    y = weights[conv + "depthwise_conv.bias"]
                    for tap in range(5):
                        y = y + buf[:, tap : tap + 8] * filt[:, tap]
                    h = (y + avg) * mx.sigmoid(gate)
                    x = x + linear(h * mx.sigmoid(h), weights, conv + "out_proj")
                    x = x + ff(x, weights, key + "feed_forward2")
                    kv = mx.concatenate([kv, feat], axis=-1)
                x = rms(start + (x - start) * 0.25, weights, key + "norm")
                skip = skip + x * scales[j + 1]
                cache.append(kv)
            x = (original + skip @ proj).reshape(n, 8, 768)
            new.append(
                mx.concatenate(
                    [history[i][:, :, steps:], mx.stack(cache, axis=1)], axis=2
                )
            )
        eps, scale = weights["out_norm.eps"], weights["out_norm.scale"]
        x = x.astype(mx.float32)
        return x * (
            scale * mx.rsqrt(mx.mean(x * x, axis=-1, keepdims=True) + eps * eps)
        ), new

    def forward_many(self, packets):
        from gigaam.onnx_utils import _run, _zeros

        pending = [state.take_ready(f, 32, end, axis=2) for f, state, end, _ in packets]
        rows = [i for i, (_, size) in enumerate(pending) if size]
        lengths = np.zeros(len(packets), dtype=np.int64)
        if not rows:
            return torch.empty(len(packets), 768, 0), lengths
        states = [packets[i][1] for i in rows]
        mel = np.zeros((len(rows), 64, 32), dtype=np.float32)
        for j, i in enumerate(rows):
            f, size = pending[i]
            if size > 32 or (size != 32 and not packets[i][2]):
                raise ValueError("unsupported GigaAM window")
            mel[j, :, :size] = f.numpy()[0]
        front = [
            state.frontend or _zeros(self.base.manifest["frontend"]["states"])
            for state in states
        ]
        counts = np.asarray([pending[i][1] for i in rows], dtype=np.int64)
        signal, valid, *next_front = _run(
            self.base.sessions["frontend"],
            [mel, counts, *(np.concatenate(v) for v in zip(*front))],
        )
        history = [
            mx.concatenate(v, axis=0)
            for v in zip(*(s.caches or self.empty for s in states))
        ]
        encoded, new = self.step(
            mx.array(signal, dtype=mx.float16),
            history,
            mx.array([s.valid for s in states]),
            mx.array(valid, dtype=mx.int32),
        )
        mx.eval(encoded, *new)
        for j, s in enumerate(states):
            s.caches = [v[j : j + 1] for v in new]
            s.frontend = [v[j : j + 1].copy() for v in next_front]
            s.valid = min(32, s.valid + int(valid[j]))
        lengths[rows] = valid
        output = np.zeros((len(packets), 768, 8), dtype=np.float32)
        output[rows] = np.asarray(encoded).transpose(0, 2, 1)
        return torch.from_numpy(output), lengths
