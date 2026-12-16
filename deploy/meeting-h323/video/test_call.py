#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Run the H.323 caller, bridge and Go SIP/SFU fixture inside one isolated namespace."""
import argparse
import contextlib
import os
import math
import struct
import selectors
import subprocess
import sys
import time

from bridge import LOCAL, udp, forward, BASE, PROFILE, SIP, TRUNK, parse
from floor import granted, parameters

CALLER_BASE = 26000
FFMPEG = "/usr/bin/ffmpeg"
START = b"\x00\x00\x00\x01"


def check(ok, reason):
    if not ok:
        raise AssertionError(reason)


def annex_b(payload):
    kind = payload[0] & 31
    if 1 <= kind <= 23:
        return START + payload
    if kind == 28:  # FU-A
        head = b""
        if payload[1] & 128:
            head = START + bytes([(payload[0] & 224) | (payload[1] & 31)])
        return head + payload[2:]
    check(kind == 24, "unexpected H.264 packet type")
    out = bytearray()
    b = payload[1:]
    while b:  # STAP-A
        n = int.from_bytes(b[:2], "big")
        check(0 < n <= len(b)-2, "bad STAP length")
        out.extend(START + b[2:n+2])
        b = b[n+2:]
    return out


def decode(video, role, target):
    args = [FFMPEG, "-v", "error", "-f", "h264", "-i", "pipe:0",
            "-vf", "scale=2:2:flags=area,format=yuv420p", "-frames:v", "1",
            "-f", "rawvideo", "pipe:1"]
    raw = subprocess.check_output(args, input=video, timeout=5)
    check(len(raw) >= 4 and abs(raw[0]-target) < 12, f"incorrect decoded {role}")
    i = video.find(START + b"\x67")
    check(i >= 0 and video[i+5] == {"baseline": 66, "high": 100}[PROFILE], "wrong SPS profile")
    print(f"H.264 {role} verified Y={raw[0]} profile_idc={video[i+5]}")


def verify_voice(audio):
    raw = subprocess.check_output([FFMPEG, "-v", "error", "-f", "mulaw", "-ar", "8000", "-i",
                                   "pipe:0", "-f", "s16le", "pipe:1"], input=audio, timeout=5)
    weights = [complex(math.cos(i*math.tau*700/8000), math.sin(i*math.tau*700/8000)) for i in range(160)]
    hits = 0
    for pos in range(0, len(raw)-319, 320):
        wave = struct.unpack_from("<160h", raw, pos)
        level = abs(sum(x*y for x, y in zip(weights, wave)))/80
        if level > 2000:
            hits += 1
    check(hits > 100, "missing 700 Hz tone")
    print(f"G.711 μ-law 700 Hz confirmed in {hits} frames")


def terminate(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=2)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()


def test_denial(number):
    with contextlib.ExitStack() as stack:
        sel = stack.enter_context(selectors.DefaultSelector())
        trunk = stack.enter_context(udp(*SIP))
        sel.register(trunk, selectors.EVENT_READ, "sip")
        bridge = subprocess.Popen([sys.executable, "-Bu", os.path.join(
            os.path.dirname(__file__), "bridge.py"), "--once"],
            env=dict(os.environ, TAYGA_H323_PEER=LOCAL, TAYGA_H323_BIND=LOCAL,
                     TAYGA_H323_NUMBERS="7001"), stdout=subprocess.PIPE, bufsize=0)
        stack.callback(terminate, bridge)
        sel.register(bridge.stdout, selectors.EVENT_READ, "bridge")
        invited = ack = ended = False
        deadline = time.monotonic() + 8
        while time.monotonic() < deadline:
            for key, _ in sel.select(0.1):
                if key.data == "sip":
                    check(number == "7001", "unauthorized extension reached SIP")
                    data, src = trunk.recvfrom(8192)
                    check(src == TRUNK, "wrong origin")
                    first, h, body = parse(data)
                    if first.startswith("ACK "):
                        check(invited, "unexpected ACK")
                        ack = True
                    else:
                        check(first.startswith("INVITE sip:7001@") and "TCP/BFCP" in body, "wrong INVITE")
                        invited = True
                        msg = ["SIP/2.0 486 Busy Here", "Via: " + h["via"], "From: " + h["from"],
                               "To: " + h["to"] + ";tag=busy", "Call-ID: " + h["call-id"],
                               "CSeq: " + h["cseq"], "Content-Length: 0", "", ""]
                        trunk.sendto("\r\n".join(msg).encode("ascii"), src)
                else:
                    line = key.fileobj.readline()
                    if not line:
                        sel.unregister(key.fileobj)
                        continue
                    check(line.strip() in (b"READY", b"END"), "unexpected media after denial")
                    if key.data == "bridge":
                        caller = subprocess.Popen(["tayga-h323-video", LOCAL, LOCAL, str(CALLER_BASE), number],
                                                  stdin=subprocess.PIPE, stdout=subprocess.PIPE, bufsize=0)
                        stack.callback(terminate, caller)
                        sel.register(caller.stdout, selectors.EVENT_READ, "caller")
                    else:
                        caller.stdin.close()
                        ended = True
            if ended and bridge.poll() is not None:
                break
        check(ended and bridge.poll() == 0 and ack == (number == "7001"), "denial did not clear line")
        print("PASS", "SIP 486 and ACK" if invited else "extension blocked before SIP")


def call(fixture):
    with contextlib.ExitStack() as stack:
        sel = stack.enter_context(selectors.DefaultSelector())

        def start(name, cmd, **env):
            proc = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                    env=dict(os.environ, **env), bufsize=0)
            stack.callback(terminate, proc)
            sel.register(proc.stdout, selectors.EVENT_READ, name)
            return proc

        sockets = [stack.enter_context(udp(LOCAL, CALLER_BASE+2*i)) for i in range(3)]
        for i, sock in enumerate(sockets):
            sel.register(sock, selectors.EVENT_READ, i)
        gateway = start("go", [fixture, "-test.v", "-test.run=^TestSIPH323Video$", "-test.timeout=50s"],
                        TAYGA_TEST_H323_VIDEO="1", TAYGA_TEST_FFMPEG=FFMPEG)
        bridge = caller = None
        routes = {}
        frames = [0, 0, 0]
        streams = [bytearray(), bytearray(), bytearray()]
        token = closed = ended = False
        post_close = 0
        deadline = time.monotonic() + 55
        while time.monotonic() < deadline and sel.get_map():
            for key, _ in sel.select(0.5):
                name = key.data
                if isinstance(name, int):
                    sock = sockets[name]
                    pkt, src = sock.recvfrom(65535)
                    check(src == (LOCAL, BASE+2*name) and len(pkt) >= 13 and pkt[0] == 128,
                          "unexpected RTP peer or header")
                    pt = pkt[1] & 127
                    check(pt == (0, 96, 97)[name], "unexpected payload mapping")
                    check(len(streams[name]) < 4*1024*1024, "capture exceeded limit")
                    if name == 0:
                        streams[0].extend(pkt[12:])
                        frames[0] += 1
                    else:
                        streams[name].extend(annex_b(pkt[12:]))
                        if pkt[1] & 128:
                            frames[name] += 1
                            if name == 1 and closed:
                                post_close += 1
                    if name != 2 and (name, "TX") in routes:
                        port, media_pt = routes[name, "TX"]
                        forward(sock, (LOCAL, port), pkt, pt, media_pt)
                    continue
                raw = key.fileobj.readline()
                if not raw:
                    sel.unregister(key.fileobj)
                    continue
                msg = raw.decode().strip()
                print(name, msg, flush=True)
                if name == "go" and "GATEWAY_READY" in msg:
                    bridge = start("bridge", [sys.executable, "-Bu", os.path.join(
                        os.path.dirname(__file__), "bridge.py"), "--once"],
                        TAYGA_H323_PEER=LOCAL, TAYGA_H323_BIND=LOCAL, TAYGA_H323_NUMBERS="7001")
                elif name == "bridge" and msg == "READY":
                    caller = start("caller", ["tayga-h323-video", LOCAL, LOCAL, str(CALLER_BASE), "7001"])
                elif name == "caller":
                    if msg == "TOKEN_RECEIVED":
                        token = True
                    elif msg.startswith("MEDIA "):
                        _, i, direction, port, pt, session = msg.split()
                        if i == "2":
                            check(token and direction == "RX" and int(session) > 2, "bad H.239 session")
                        check(int(port) == BASE+2*int(i), "wrong external RTP port")
                        routes[int(i), direction] = (int(port), int(pt))
                    elif msg == "CLOSED 2 RX":
                        closed = True
                    elif msg == "END":
                        ended = True
                        caller.stdin.close()
            if ended and gateway.poll() is not None and bridge.poll() is not None:
                break
            if gateway.returncode not in (None, 0):
                break
            if bridge is not None and bridge.poll() not in (None, 0):
                break
        check(gateway.poll() == 0 and bridge and bridge.poll() == 0 and ended, "call did not complete")
        print(f"RTP frames PCMU={frames[0]}, camera={frames[1]}, slides={frames[2]}, after H.239 release={post_close}")
        check(frames[0] > 100 and min(frames[1:]) > 15 and post_close >= 3, "missing media")
        check(len({(i, direction) for i, direction in routes}) == 5, "incomplete H.245")
        decode(streams[1], "camera", 81)
        decode(streams[2], "presentation", 235)
        verify_voice(streams[0])
        print("PASS H.323 / H.239 / BFCP / SIP / WebRTC")


def test_floor():
    valid = ("application 32000 TCP/BFCP *\r\na=setup:passive\r\na=connection:new\r\n"
             "a=floorctrl:s-only\r\na=floorid:1 mstrm:32\r\na=bfcpver:1\r\na=confid:7\r\na=userid:5\r\n")
    check(parameters(valid) == (32000, 7, 5), "wrong SDP")
    check(not granted(bytes.fromhex("04040001")), "idle floor granted")
    check(granted(bytes.fromhex("04040001 1e0c0001 22080001 0a040300")), "missing grant")
    check(not granted(bytes.fromhex("04040001 1e0c0001 22080001 0a040400")), "rejection granted")
    for test in (lambda: parameters(valid.replace("mstrm:32", "mstrm:64")),
                 lambda: parameters(valid + "c=IN IP4 192.0.2.1\r\n"),
                 lambda: parameters(valid.replace("userid:5", "userid:65536")),
                 lambda: granted(bytes.fromhex("04040002")),
                 lambda: granted(bytes.fromhex("04000001"))):
        try:
            test()
        except ValueError:
            continue
        raise AssertionError("invalid floor accepted")
    print("PASS BFCP monitoring and input validation")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--fixture")
    opt = parser.parse_args()
    test_floor()
    if opt.fixture:
        test_denial("7002")
        test_denial("7001")
        call(opt.fixture)
