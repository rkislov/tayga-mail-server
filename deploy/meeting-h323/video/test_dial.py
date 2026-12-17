#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""A real H323Plus callee on a second loopback address. No external dialing."""
import contextlib
import json
import os
import selectors
import subprocess
import sys
import time

from bridge import AUDIO, LOCAL, PROFILE
from test_call import check, terminate, decode, FFMPEG, CALLER_BASE
from test_pool import Caller, TERMINALS


def run(fixture):
    with contextlib.ExitStack() as stack:
        sel = stack.enter_context(selectors.DefaultSelector())

        def start(name, cmd, **env):
            proc = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                    env=dict(os.environ, **env), bufsize=0)
            stack.callback(terminate, proc)
            sel.register(proc.stdout, selectors.EVENT_READ, name)
            return proc

        audio = os.getenv("TAYGA_H323_AUDIO", "pcmu")
        ip = TERMINALS[0]
        peers = {ip: {"numbers": ["7002"], "dial": ["8201"], "profile": PROFILE, "audio": audio}}
        start("pool", [sys.executable, "-Bu", "/work/bridge.py"],
              TAYGA_H323_PEERS=json.dumps(peers), TAYGA_H323_SLOTS="50")

        def listen(name, cmd, **env):
            return start("callee", ["tayga-h323-video", ip, LOCAL, str(CALLER_BASE), "listen"], **env)

        callee = Caller(0, stack, sel, listen)
        callee.audio_pt = AUDIO[audio][0]
        gw = start("go", [fixture, "-test.run=^TestOutgoingH323$", "-test.v", "-test.timeout=55s"],
                   TAYGA_TEST_H323_DIAL="1", TAYGA_TEST_FFMPEG=FFMPEG)
        deadline = time.monotonic() + 60
        calls = 0
        released = False
        while time.monotonic() < deadline:
            for key, _ in sel.select(0.1):
                name = key.data
                if isinstance(name, tuple):
                    callee.packet(key.fileobj, name[1])
                    continue
                raw = key.fileobj.readline()
                if not raw:
                    sel.unregister(key.fileobj)
                    continue
                msg = raw.decode().strip()
                print(name, msg)
                if name == "callee":
                    if msg.startswith("CALL "):
                        calls += 1
                        check(msg == "CALL 8201", "unauthorized call")
                        callee.proc.stdin.write(b"OK\n")
                    else:
                        callee.control(msg)
                if name == "pool" and msg == "LINE_RELEASED 0":
                    released = True
            if gw.poll() is not None:
                check(gw.returncode == 0, "gateway failed")
                if callee.ended and released:
                    break
        check(calls == 1 and released and callee.ended and gw.poll() == 0, "incomplete dial")
        check(len(callee.routes) == 4 and min(callee.frames[:2]) >= 15, "missing media")
        decode(callee.streams[1], "outgoing camera", 81, PROFILE)
        size = subprocess.check_output(["ffprobe", "-v", "error", "-select_streams", "v:0",
                                        "-show_entries", "stream=width,height", "-of", "csv=p=0",
                                        "pipe:0"], input=callee.streams[1], timeout=10)
        check(size.strip() == b"1280,720", "not HD")
        print("PASS outgoing H.323", audio, PROFILE, "1280x720, frames", callee.frames[:2])


if __name__ == "__main__":
    run(sys.argv[1])
