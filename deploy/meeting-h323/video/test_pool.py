#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Exercise two concurrent H.323 callers and reuse of a single released line."""
import argparse
import contextlib
import json
import math
import os
import selectors
import socket
import struct
import subprocess
import sys
import time
from unittest.mock import patch

from bridge import LOCAL, BASE, SIP, PROFILE, forward, udp
from pool import settings
from test_call import check, terminate, annex_b, decode, FFMPEG, CALLER_BASE


TERMINALS = ("127.0.0.2", "127.0.0.3")
PROFILES = (PROFILE, os.getenv("TAYGA_TEST_H323_SECOND", PROFILE))


def check_config():
    for value in ('{"127.0.0.1":{"numbers":["7001"],"dial":["8;202"]}}',
                  '{"127.0.0.1":{"numbers":["7001"],"dial":["8201","8201"]}}',
                  '{"127.0.0.1":{"numbers":["7001"],"audio":"unknown"}}',
                  '{}', '{"127.0.0.1":{},"127.0.0.1":{"numbers":["7001"]}}',
                  '{"0.0.0.0":{"numbers":["7001"]}}', '{"127.0.0.1":{"numbers":["7001"],"limit":3}}',
                  '{"127.0.0.1":{"numbers":["7001"],"profile":"unknown"}}',
                  '{"127.0.0.1":{"numbers":["7001","7001"]}}', '{"127.0.0.1":{"numbers":["x"]}}'):
        with patch.dict(os.environ, TAYGA_H323_PEERS=value, TAYGA_H323_SLOTS="2"):
            try:
                settings()
            except ValueError:
                continue
            raise AssertionError("accepted invalid terminal map")
    print("PASS strict terminal map")


def check_numbers():
    # 7011 exists but the first terminal must never reach it.
    peers = {TERMINALS[0]: {"numbers": ["7001"]}, TERMINALS[1]: {"numbers": ["7011"]}}
    with contextlib.ExitStack() as stack:
        trunk = stack.enter_context(udp(*SIP))
        bridge = subprocess.Popen([sys.executable, "-Bu", "/work/bridge.py"],
                                  env=dict(os.environ, TAYGA_H323_PEERS=json.dumps(peers)),
                                  stdout=subprocess.PIPE, bufsize=0)
        stack.callback(terminate, bridge)
        caller = None
        sel = stack.enter_context(selectors.DefaultSelector())
        sel.register(trunk, selectors.EVENT_READ)
        sel.register(bridge.stdout, selectors.EVENT_READ)
        deadline = time.monotonic() + 8
        while time.monotonic() < deadline:
            for key, _ in sel.select(0.1):
                check(key.fileobj is bridge.stdout, "another terminal's number reached SIP")
                line = key.fileobj.readline()
                check(line and not line.startswith(b"LINE_FAILED"), "pool failed during denial")
                if line.startswith(b"POOL_READY"):
                    caller = subprocess.Popen(["tayga-h323-video", TERMINALS[0], LOCAL,
                                               str(CALLER_BASE), "7011"],
                                              stdin=subprocess.PIPE, stdout=subprocess.PIPE)
                    stack.callback(terminate, caller)
                elif line.startswith(b"LINE_RELEASED"):
                    caller.stdin.close()
                    caller.wait(timeout=2)
                    check(b"END" in caller.stdout.read(), "denial did not end H.323 call")
                    trunk.setblocking(False)
                    try:
                        trunk.recvfrom(8192)
                    except BlockingIOError:
                        print("PASS peer-specific extension blocked before SIP")
                        return
                    raise AssertionError("forbidden extension reached SIP")
        raise AssertionError("extension denial timed out")


def tone_blocks(audio):
    raw = subprocess.check_output([FFMPEG, "-v", "error", "-f", "mulaw", "-ar", "8000", "-i",
                                   "pipe:0", "-f", "s16le", "pipe:1"], input=audio, timeout=5)
    tones = (700, 1100)
    weights = [[complex(math.cos(i*math.tau*f/8000), math.sin(i*math.tau*f/8000))
                for i in range(160)] for f in tones]
    for pos in range(0, len(raw)-319, 320):
        wave = struct.unpack_from("<160h", raw, pos)
        yield tuple(abs(sum(x*y for x, y in zip(factors, wave)))/80 > 2000 for factors in weights)


def verify_tones(audio, index):
    blocks = list(tone_blocks(audio))
    hits = [sum(b[i] for b in blocks) for i in range(2)]
    print(f"room {index} verified tones 700Hz={hits[0]} 1100Hz={hits[1]}")
    check(hits[index] >= 100 and not hits[1-index], "missing or crossed audio")


class Caller:
    def __init__(self, number, stack, sel, start):
        self.slot = number % 2
        self.bind = CALLER_BASE + 8*number
        self.ip = TERMINALS[self.slot]
        self.profile = PROFILES[self.slot]
        self.routes = {}
        self.audio_pt = 0
        self.token = self.ended = False
        self.frames = [0, 0, 0]
        self.streams = [bytearray(), bytearray(), bytearray()]
        for i in range(3):
            s = stack.enter_context(udp(self.ip, self.bind + 2*i))
            sel.register(s, selectors.EVENT_READ, (self, i))
        self.proc = start(self, ["tayga-h323-video", self.ip, LOCAL, str(self.bind),
                                 ("7001", "7011")[self.slot]], TAYGA_H323_PROFILE=self.profile)

    def control(self, msg):
        if msg == "TOKEN_RECEIVED":
            self.token = True
        elif msg.startswith("MEDIA "):
            _, i, direction, port, pt, session = msg.split()
            if i == "2":
                check(self.token and direction == "RX" and int(session) > 2, "wrong H.239")
            check(int(port) == BASE+8*self.slot+2*int(i), "overlapping H.245 port")
            self.routes[int(i), direction] = int(port), int(pt)
        elif msg == "END":
            self.ended = True
            self.proc.stdin.close()

    def packet(self, sock, i):
        packet, src = sock.recvfrom(65535)
        check(src == (LOCAL, BASE+8*self.slot+2*i), "wrong RTP source")
        check(12 < len(packet) <= 8192 and packet[0] == 128, "invalid header")
        pt = packet[1] & 127
        check(pt == (self.audio_pt, 96, 97)[i], "wrong payload type")
        check(len(self.streams[i]) < 4*1024*1024, "capture too long")
        self.streams[i].extend(annex_b(packet[12:], self.profile) if i else packet[12:])
        if not i or packet[1] & 128:
            self.frames[i] += 1
        if i != 2 and (i, "TX") in self.routes:
            port, dst_pt = self.routes[i, "TX"]
            forward(sock, (LOCAL, port), packet, pt, dst_pt)

    def verify(self):
        print(f"room {self.slot} frames audio/camera/slides={self.frames}")
        check(self.ended and len(self.routes) == 5 and min(self.frames) >= 15, "missing channels")
        decode(self.streams[1], "camera", (81, 235)[self.slot], self.profile)
        decode(self.streams[2], "slides", (235, 41)[self.slot], self.profile)
        verify_tones(self.streams[0], self.slot)


def probe(ip):
    # A rejected connection must be closed without reaching the SIP trunk.
    with socket.create_connection((LOCAL, 1720), timeout=2, source_address=(ip, 0)) as conn:
        check(not conn.recv(1), "unexpected extra slot")


def run(fixture):
    with contextlib.ExitStack() as stack:
        sel = stack.enter_context(selectors.DefaultSelector())

        def start(name, cmd, **env):
            proc = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                    env=dict(os.environ, **env), bufsize=0)
            stack.callback(terminate, proc)
            sel.register(proc.stdout, selectors.EVENT_READ, name)
            return proc

        gw = start("go", [fixture, "-test.run=^TestSIPH323Pool$", "-test.v", "-test.timeout=70s"],
                   TAYGA_TEST_H323_POOL="1", TAYGA_TEST_FFMPEG=FFMPEG)
        bridge = None
        callers = []
        denied = released = 0
        deadline = time.monotonic() + 80
        while time.monotonic() < deadline:
            for key, _ in sel.select(0.25):
                name = key.data
                if isinstance(name, tuple):
                    name[0].packet(key.fileobj, name[1])
                    continue
                raw = key.fileobj.readline()
                if not raw:
                    sel.unregister(key.fileobj)
                    continue
                msg = raw.decode().strip()
                if isinstance(name, Caller):
                    name.control(msg)
                    continue
                print(name, msg, flush=True)
                if name == "go":
                    if "GATEWAY_READY" in msg:
                        peers = {ip: {"numbers": [("7001","7011")[i]], "profile": PROFILES[i]}
                                 for i, ip in enumerate(TERMINALS)}
                        peers[LOCAL] = {"numbers": ["7001"]}  # allowed peer, but no free slot
                        bridge = start("pool", [sys.executable, "-Bu", "/work/bridge.py"],
                                       TAYGA_H323_PEERS=json.dumps(peers), TAYGA_H323_SLOTS="2")
                    if "BOTH_ADMITTED" in msg:
                        probe(LOCAL)
                elif msg == "POOL_READY 2":
                    probe("127.0.0.4")
                    callers.append(Caller(0, stack, sel, start))
                elif msg == "LINE_ACTIVE 0" and len(callers) == 1:
                    probe(TERMINALS[0])  # a free slot, but this address is at its limit
                    callers.append(Caller(1, stack, sel, start))
                elif msg == "LINE_DENIED":
                    denied += 1
                elif msg.startswith("LINE_RELEASED"):
                    released += 1
                    if msg == "LINE_RELEASED 0" and len(callers) == 2:
                        check(not callers[1].ended, "second terminal lost")
                        callers.append(Caller(2, stack, sel, start))
                elif msg.startswith("LINE_FAILED"):
                    raise AssertionError(msg)
            check(gw.poll() in (None, 0) and (bridge is None or bridge.poll() is None), "service died")
            if gw.poll() == 0 and released == 3 and all(c.ended for c in callers):
                break
        check(len(callers) == 3 and denied == 3 and released == 3, "pool admission or release failed")
        check(gw.poll() == 0, "missing SFU confirmation")
        for c in callers:
            c.verify()
        bridge.terminate()
        check(bridge.wait(timeout=5) == 0, "pool shutdown failed")
        print("PASS H.323 pool: 2 concurrent rooms, 3 calls, 3 refusals, slots reused and released")


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--fixture", required=True)
    opt = parser.parse_args()
    check_config()
    check_numbers()
    run(opt.fixture)
