#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""50 simultaneous, bidirectional 720p H.323 calls through 25 real SFU rooms."""
import contextlib
from collections import deque
from concurrent.futures import ThreadPoolExecutor
import json
import multiprocessing
import os
import re
import selectors
import socket
import statistics
import struct
import subprocess
import sys
import time

from bridge import LOCAL, udp
from test_call import check, terminate, annex_b, FFMPEG, START
from test_pool import tone_blocks

MODE = os.getenv("TAYGA_TEST_PROFILE", "baseline")
check(MODE in ("baseline", "hevc", "mixed", "hybrid"), "invalid HD test profile")


HYBRID_CONVERSIONS = int(os.getenv("TAYGA_TEST_HYBRID_CONVERSIONS", "6"))
check(MODE != "hybrid" or 2 <= HYBRID_CONVERSIONS <= 46 and HYBRID_CONVERSIONS % 2 == 0,
      "hybrid requires both native profiles and cross-codec pairs")


def profile(i):
    # Keep both AVC and HEVC native pairs alongside the cross-codec pairs.
    if MODE == "hybrid" and i >= HYBRID_CONVERSIONS:
        return "hevc" if (i // 2) % 2 else "baseline"
    if MODE in ("mixed", "hybrid"):
        return "hevc" if i % 2 else "baseline"
    return MODE


def peer_ip(i):
    return "127.0.0.3" if profile(i) == "hevc" else "127.0.0.2"


PORTS = int(os.getenv("TAYGA_TEST_PORTS", "50"))
check(MODE != "hybrid" or PORTS == 50, "hybrid requires 50 ports")
check(2 <= PORTS <= 50 and PORTS%2 == 0, "invalid port count")
NUMBERS = [str(700+i//2) + str(i%2+1) for i in range(PORTS)]


def tone(hz):
    return subprocess.check_output([FFMPEG, "-v", "error", "-f", "lavfi", "-i",
        f"sine=frequency={hz}:sample_rate=8000:duration=0.02", "-af", "volume=2",
        "-f", "mulaw", "pipe:1"], timeout=5)


def tag(i):
    # Six high-contrast blocks survive quantization and YUV range conversion.
    return ",".join(f"drawbox=x={bit*100}:y=0:w=100:h=80:color="
                    + ("white" if i & (1 << bit) else "black") + ":t=fill"
                    for bit in range(6))


def clip(i):
    # A full 30-frame GOP with a scrolling high-contrast region. The top
    # row carries the independent camera identifier.
    source = (f"color=black:s=1280x720:r=30,lutyuv=y={20+4*i},"
              f"drawbox=x=30:y=130:w=250:h=380:color=white:t=fill,scroll=horizontal=0.02,{tag(i)}")
    rate = []
    if os.getenv("TAYGA_TEST_TEXTURE") == "1":
        source = f"testsrc2=s=1280x720:r=30,{tag(i)}"
        rate = ["-b:v","1600k","-maxrate","1600k","-bufsize","800k"]
    if profile(i) == "hevc":
        raw = subprocess.check_output([FFMPEG, "-v", "error", "-f", "lavfi", "-i", source,
            "-frames:v", "30", "-pix_fmt","yuv420p","-c:v","libx265","-threads","1",
            "-preset","ultrafast","-tune","zerolatency","-profile:v","main",*rate,
            "-x265-params","level-idc=3.1:pools=none:frame-threads=1:log-level=error:bframes=0:"
            "info=0:aud=1:repeat-headers=1:open-gop=0:scenecut=0:keyint=30",
            "-f","hevc","pipe:1"],timeout=12)
        frames = []
        for nal in re.split(b"\x00\x00\x00?\x01", raw)[1:]:
            if (nal[0] >> 1) & 63 == 35:
                frames.append([])
            else:
                frames[-1].append(nal)
        check(len(frames) == 30 and all(frames), "missing H.265 pictures")
        return frames
    raw = subprocess.check_output([FFMPEG, "-v", "error", "-f", "lavfi", "-i",source,
        "-frames:v", "30", "-pix_fmt","yuv420p","-c:v","libx264","-threads","1",
        "-preset","ultrafast","-tune","zerolatency","-profile:v","baseline","-level:v","3.1",
        *rate,"-g","30","-x264-params","slice-max-size=1000:aud=1:repeat-headers=1:scenecut=0",
        "-f","h264","pipe:1"],timeout=10)
    frames = []
    for nal in re.split(b"\x00\x00\x00?\x01", raw)[1:]:
        if nal[0]&31 == 9:
            frames.append([])
            continue
        check(len(nal) <= 1200, "oversize slice")
        frames[-1].append(nal)
    check(len(frames) == 30 and all(frames), "missing pictures")
    return frames


def frame(i):
    # Each source has a unique identifier. Limit slice sizes to fit a single NALU per packet.
    raw = subprocess.check_output([FFMPEG, "-v", "error", "-f", "lavfi", "-i",
        f"color=black:s=1280x720:r=30,lutyuv=y={20+4*i},{tag(i)}", "-frames:v", "1",
        "-c:v", "libx264", "-threads", "1", "-profile:v", "baseline", "-level:v", "3.1",
        "-x264-params", "slice-max-size=1000", "-f", "h264", "pipe:1"], timeout=8)
    parts = re.split(b"\x00\x00\x00?\x01", raw)[1:]
    check(parts and max(map(len, parts)) <= 1200, "source packetization")
    return parts


def packetize(picture, codec):
    for nal in picture:
        if len(nal) <= 1160:
            yield nal
            continue
        check(codec == "hevc", "oversized H.264 test slice")
        head = bytes([(nal[0] & 129) | 98, nal[1]])
        for i in range(2, len(nal), 1157):
            fu = ((nal[0] >> 1) & 63) | (128 if i == 2 else 0) | (64 if i+1157 >= len(nal) else 0)
            yield head + bytes([fu]) + nal[i:i+1157]


class Terminal:
    def __init__(self, i, start, sel, stack, frames, fps):
        self.index = i
        self.offset = i*5*fps//PORTS
        self.profile = profile(i)
        self.payloads = [list(packetize(picture, self.profile)) for picture in frames[i]]
        self.fps = fps
        self.expected = [b"".join(START+data for data in picture) for picture in frames[i ^ 1]]
        self.peer_offset = (i ^ 1)*5*fps//PORTS
        self.picture = bytearray()
        self.mismatches = set()
        self.routes = {}
        self.arrivals = {}
        self.duplicates = 0
        self.last_seq = None
        self.last_ts = None
        self.incomplete = False
        self.stream = bytearray()
        self.recovered = bytearray()
        self.segments = []
        self.parameter_set = None
        self.recover_at = None
        self.sound = deque(maxlen=16500)
        self.frames = self.audio = self.sequence = 0
        base = 26000 + 8*i
        self.sockets = [stack.enter_context(udp(peer_ip(i), base+2*k)) for k in range(2)]
        for k, s in enumerate(self.sockets):
            sel.register(s, selectors.EVENT_READ, (self, k))
        self.proc = start(self, ["tayga-h323-video", peer_ip(i), LOCAL, str(base), NUMBERS[i]],
                          TAYGA_H323_PROFILE=self.profile)

    def control(self, msg):
        if msg.startswith("MEDIA "):
            _, i, d, port, pt, _ = msg.split()
            self.routes[int(i), d] = (int(port), int(pt))

    def speak(self, n, samples):
        port, pt = self.routes[0, "TX"]
        header = struct.pack("!BBHII", 128, pt, n & 65535, n*160, 2000+self.index)
        self.sockets[0].sendto(header+samples[self.index % 2], (LOCAL, port))

    def publish(self, n, fps):
        port, pt = self.routes[1, "TX"]
        # Bring cameras online over five seconds before the steady window.
        offset = self.offset
        if n <= offset:
            return
        picture = self.payloads[(n-1-offset)%len(self.payloads)]
        for j, data in enumerate(picture):
            self.sequence += 1
            header = struct.pack("!BBHII", 128, pt | (128 if j+1 == len(picture) else 0),
                                 self.sequence&65535, n*90000//fps, 1000+self.index)
            self.sockets[1].sendto(header+data, (LOCAL, port))

    def read(self, k):
        # A camera can send many NALs per frame. Drain bounded bursts even
        # while the test generator is catching up under encoder contention.
        for _ in range(32):
            try:
                packet, addr = self.sockets[k].recvfrom(8192, socket.MSG_DONTWAIT)
            except BlockingIOError:
                break
            self.consume(k, packet, addr)

    def consume(self, k, packet, addr):
        if (k, "RX") not in self.routes:
            return
        port, pt = self.routes[k, "RX"]
        check(addr == (LOCAL, port) and packet[1]&127 == pt, "misdirected media")
        if not k:
            self.audio += 1
            check(len(packet) == 172, "expected 20ms G.711")
            self.sound.append((time.monotonic(), packet[12:]))
            return
        fragment = annex_b(packet[12:], self.profile)
        if len(self.stream) < 1024*1024:
            self.stream.extend(fragment)
        seq, stamp = struct.unpack_from("!HI", packet, 2)
        if self.last_ts != stamp:
            self.incomplete = False
            self.picture.clear()
        if len(self.picture) + len(fragment) > 2 << 20:
            self.incomplete = True
        else:
            self.picture.extend(fragment)
        if self.last_seq is not None and (seq-self.last_seq)&65535 != 1:
            self.incomplete = True
        self.last_seq, self.last_ts = seq, stamp
        if packet[1]&128 and not self.incomplete:
            if stamp in self.arrivals:
                self.duplicates += 1
            self.arrivals[stamp] = time.monotonic()
            # Record the first complete random access picture of each new
            # configuration. Decode after hangup, outside the load interval.
            if len(self.segments) < 12 and len(self.picture) > 5 and self.picture.startswith(START):
                for nal in self.picture.split(START, 5)[1:]:
                    if not nal or len(nal) > 4096:
                        continue
                    if ((nal[0]>>1)&63 == 33 if self.profile == "hevc" else nal[0]&31 == 7):
                        if self.parameter_set != nal:
                            self.parameter_set = nal
                            self.segments.append((stamp, bytes(self.picture)))
                        break
            if self.recover_at and stamp >= self.recover_at and len(self.recovered) < 1024*1024:
                # Decode independently after disruption, starting at VPS/SPS.
                if self.recovered or any(nal and ((nal[0]>>1)&63 == 32 if self.profile == "hevc"
                                                   else nal[0]&31 == 7) for nal in self.picture.split(START)):
                    self.recovered.extend(self.picture)
            # Match every NAL on routes where encoded pictures must remain unchanged.
            index = (stamp*self.fps+89999)//90000 - self.peer_offset - 1
            if self.picture != self.expected[index % len(self.expected)]:
                self.mismatches.add(stamp)
            self.frames += 1

    def measure_audio(self, start, duration):
        # Decode after the calls, not on the real-time send/receive loop.
        stop = start + duration
        window = [(stamp, data) for stamp, data in self.sound if start <= stamp < stop]
        blocks = list(tone_blocks(b"".join(b for _, b in window))) if window else []
        check(len(blocks) == len(window), "invalid audio length")
        peer = (self.index ^ 1) % 2
        heard = [item[0] for item, hits in zip(window, blocks) if hits[peer]]
        foreign = sum(hits[1-peer] for hits in blocks)
        gap = max(b-a for a, b in zip([start]+heard, heard+[stop]))
        gaps = [b-a for a,b in zip([start]+heard, heard+[stop])]
        stamps = [s for s,_ in window]
        rtp_gap = max(b-a for a,b in zip([start]+stamps, stamps+[stop]))
        print("TIMING", self.index, "rtp_gap_ms", round(rtp_gap*1000,1),
              "worst_at", round(([start]+heard)[gaps.index(gap)]-start,3))
        print("VOICE", self.index, "received", len(blocks), "matched", len(heard),
              "expected", duration*50, "foreign", foreign, "gap_ms", round(gap*1000, 1))
        return len(heard) >= duration*50*.95 and not foreign and gap < .2

    def verify(self):
        check(self.audio > 10 and self.frames >= 5, "no media on " + str(self.index))
        sizes = [self.verify_picture(buf) for _, buf in self.segments]
        if not sizes:
            sizes = [self.verify_picture(self.stream)]
        if self.recover_at:
            check(self.recovered, "missing post-recovery keyframe")
            sizes.append(self.verify_picture(self.recovered))
        # Sample the receiver gap at each new SPS, including a possible
        # lost picture immediately before the cutover. Exclude initial setup.
        previous = {}
        last = None
        for stamp, now in self.arrivals.items():
            if last is not None:
                previous[stamp] = 1000*(now-last)
            last = now
        for i,(stamp,_) in enumerate(self.segments[1:], 1):
            if sizes[i] != sizes[i-1]:
                print("SWITCH", self.index, "from", sizes[i-1], "to", sizes[i],
                      "gap_ms", round(previous[stamp],1), "stamp", stamp)
        print("DECODE", self.index, "heights", ",".join(map(str, sizes)))
        return sizes

    def verify_picture(self, stream):
        raw = subprocess.check_output([FFMPEG, "-v", "error", "-threads", "1", "-f", "hevc" if self.profile == "hevc" else "h264",
            "-i", "pipe:0", "-frames:v", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1"],
            input=stream, timeout=8)
        dimensions = [(w,h) for w,h in ((1280,720),(960,540),(640,360)) if len(raw)==w*h*3//2]
        check(dimensions, "wrong decoded dimensions")
        w, h = dimensions[0]
        values = [raw[(40*h//720)*w+(50+bit*100)*w//1280] for bit in range(6)]
        camera = sum((v > 128) << bit for bit, v in enumerate(values))
        check(all(v < 65 or v > 180 for v in values) and camera == self.index ^ 1,
              f"foreign camera on {self.index}, decoded {camera} values {values}")
        return h


def voice_loop(lines, samples, begin, seconds, result):
    # This fixture runs in Linux. Use a separate interpreter and selector
    # so reading a large IDR on 50 ports cannot postpone the next G.711 tick.
    sent = 0
    peak = 0
    previous = None
    with result, selectors.DefaultSelector() as sel:
        for t in lines:
            sel.register(t.sockets[0], selectors.EVENT_READ, t)
        while time.monotonic() < begin+11+seconds:
            due = begin+sent/50
            for key, _ in sel.select(max(0, due-time.monotonic())):
                key.data.read(0)
            now = time.monotonic()
            if now >= due:
                if previous is not None and begin+10 <= now < begin+10+seconds:
                    peak = max(peak, now-previous)
                previous = now
                for t in lines:
                    t.speak(sent, samples)
                sent += 1
        result.send(peak)
        for t in lines:
            result.send((t.index, t.audio, t.sound))


def start_voice_loop(lines, samples, begin, seconds, sel, stack):
    # All clip preparation threads have joined. Only the probe process
    # touches the terminal audio sockets until the end of the run.
    ctx = multiprocessing.get_context("fork")
    reader, writer = ctx.Pipe(duplex=False)
    for t in lines:
        sel.unregister(t.sockets[0])
    task = ctx.Process(target=voice_loop, args=(lines, samples, begin, seconds, writer))
    task.start()
    writer.close()

    def close():
        reader.close()
        if task.is_alive():
            task.terminate()
        task.join(2)
        if task.is_alive():
            task.kill()
            task.join()
        task.close()

    stack.callback(close)

    def collect():
        check(reader.poll(5), "audio probe did not complete")
        peak = reader.recv()
        for t in lines:
            check(reader.poll(5), "missing audio probe result")
            index, t.audio, t.sound = reader.recv()
            check(index == t.index, "wrong probe socket")
        task.join(3)
        check(task.exitcode == 0, "audio probe failed")
        return peak
    return collect


def run(fixture, fps):
    check(5 <= fps <= 30, "invalid fps")
    samples = [tone(700), tone(1100)] if os.getenv("TAYGA_TEST_VOICE") == "1" else []
    print("Audio:", "bidirectional tones" if samples else "microphones muted")
    motion = os.getenv("TAYGA_TEST_MOTION") == "1"
    print("Source:", "moving, 30-frame GOP" if motion else "static, all I frames")
    print("Profiles:", MODE)
    if MODE=="hybrid":
        print("Hybrid conversions", HYBRID_CONVERSIONS)
    check(motion or MODE == "baseline", "HEVC fixture requires a moving source")
    # Prepare independent clips before the clock starts. Do not contend
    # with the measured workers during the call.
    with ThreadPoolExecutor(max_workers=4) as prepare:
        frames = list(prepare.map(clip if motion else lambda i: [frame(i)], range(PORTS)))
    total = sum(len(nal) for stream in frames for frame_data in stream for nal in frame_data)
    print("Source kbps per camera", round(total*8*fps/len(frames[0])/PORTS/1000, 1))
    with contextlib.ExitStack() as stack:
        sel = stack.enter_context(selectors.DefaultSelector())

        def start(name, cmd, **env):
            proc = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                    env=dict(os.environ, **env), bufsize=0)
            stack.callback(terminate, proc)
            sel.register(proc.stdout, selectors.EVENT_READ, name)
            return proc

        gw = start("go", [fixture, "-test.run=^TestH323HDPorts$", "-test.v", "-test.timeout=420s"],
                   TAYGA_TEST_H323_HD="1", TAYGA_TEST_FFMPEG=FFMPEG)
        peers = {}
        for i, number in enumerate(NUMBERS):
            rule = peers.setdefault(peer_ip(i), {"profile": profile(i), "limit": 0, "numbers": []})
            rule["numbers"].append(number)
            rule["limit"] += 1
        start("pool", [sys.executable, "-Bu", "/work/bridge.py"],
              TAYGA_H323_PEERS=json.dumps(peers), TAYGA_H323_SLOTS=str(PORTS))
        ready = set()
        admitted = ending = False
        lines = []
        sent = released = 0
        collect = None
        begin = None
        sample = None
        published = {}
        seconds = int(os.getenv("TAYGA_TEST_SECONDS", "12"))
        check(10 <= seconds <= 300, "invalid sample time")
        disruption = os.getenv("TAYGA_TEST_DISRUPTION")
        limit = int(os.getenv("TAYGA_TEST_ENCODER_SLOTS") or 0)
        if limit:
            check(0 < limit < PORTS and MODE == "mixed" and samples and not disruption, "invalid encoder budget")
        triggered = False
        if disruption:
            check(seconds >= 20 and samples and (MODE == "mixed" or (MODE=="hybrid" and disruption=="audio")), "fault test requires 20s with sound")
        passed = False
        deadline = time.monotonic() + seconds + 65
        while time.monotonic() < deadline:
            for key, _ in sel.select(.005):
                name = key.data
                if isinstance(name, tuple):
                    name[0].read(name[1])
                    continue
                raw = key.fileobj.readline()
                if not raw:
                    sel.unregister(key.fileobj)
                    continue
                msg = raw.decode().strip()
                if isinstance(name, Terminal):
                    name.control(msg)
                    check(ending or msg != "END", "unexpected hangup " + str(name.index))
                elif name == "go":
                    print(name, msg)
                    if "GATEWAY_READY" in msg:
                        ready.add(name)
                    if "ALL_CONNECTED" in msg:
                        admitted = True
                elif "POOL_READY" in msg:
                    ready.add(name)
                elif "LINE_RELEASED" in msg:
                    released += 1
                elif "FAILED" in msg or "DENIED" in msg:
                    print(name, msg)
            if len(ready) == 2 and len(lines) < PORTS:
                i = len(lines)
                if i < 6 or len(lines[i-6].routes) >= 4:
                    lines.append(Terminal(i, start, sel, stack, frames, fps))
            if admitted and not ending and all(len(t.routes) >= 4 for t in lines):
                now = time.monotonic()
                if begin is None:
                    begin = now
                    if samples:
                        collect = start_voice_loop(lines, samples, begin, seconds, sel, stack)
                # Leave a one-second margin for in-flight pictures from the
                # two-second reference interval before interrupting the worker.
                if disruption and not triggered and now >= begin + 13:
                    for t in lines:
                        t.recover_at = (10+seconds-4)*90000
                    with open(os.environ["TAYGA_TEST_TRIGGER"], "x"):
                        triggered = True
                # Keep the decoders running continuously through both boundaries.
                # One more second of traffic also flushes the last measured picture.
                warmup = 10*fps
                if sample is None and sent == warmup:
                    sample = [t.frames for t in lines]
                    print("warmup", sum(sample), "/", sum(sent-t.offset for t in lines))
                if now >= begin + sent/fps and sent < fps*(11+seconds):
                    sent += 1
                    published[sent*90000//fps] = now
                    for t in lines:
                        t.publish(sent, fps)
                if sent == fps*(11+seconds) and now >= begin+12+seconds:
                    times = {ts: start for ts, start in published.items() if 10*90000 < ts <= (10+seconds)*90000}
                    if os.path.exists("/proc/net/snmp"):
                        with open("/proc/net/snmp", encoding="ascii") as counters:
                            for line in counters:
                                if line.startswith("Udp:"):
                                    print(line.strip())
                    starts = list(times.values())
                    source_rate = (len(starts)-1)/(starts[-1]-starts[0])
                    source_gap = max(1000*(b-a) for a,b in zip(starts,starts[1:]))
                    print("source delivery fps", round(source_rate, 4), "source_gap_ms", round(source_gap, 1))
                    measured = []
                    worst_gap = worst_p95 = 0
                    lowest_rate = float("inf")
                    for t in lines:
                        actual = [(ts, t.arrivals[ts]) for ts in times if ts in t.arrivals]
                        measured.append(len(actual))
                        delay = [1000*(when-times[ts]) for ts, when in actual]
                        gap = max((1000*(b[1]-a[1]) for a,b in zip(actual,actual[1:])), default=0)
                        p95 = statistics.quantiles(delay, n=100, method="inclusive")[94] if len(delay)>1 else float("inf")
                        worst_gap, worst_p95 = max(gap,worst_gap), max(p95,worst_p95)
                        span = actual[-1][1] - actual[0][1] if len(actual)>1 else 0
                        rate = (len(actual)-1)/span if span>0 else 0
                        lowest_rate = min(lowest_rate, rate)
                        print("PORT",t.index,"frames",len(actual),"fps",round(len(actual)/seconds,2),
                              "p95_ms",round(p95,1),"gap_ms",round(gap,1),"duplicates",t.duplicates,"arrival_fps",round(rate,4))
                    print("steady delivery", sum(measured), "/", len(times)*PORTS,
                          "minimum", min(measured), "/", len(times), "worst_p95_ms",round(worst_p95,1),
                          "max_gap_ms",round(worst_gap,1),"min_arrival_fps",round(lowest_rate,4))
                    force = os.getenv("TAYGA_TEST_FORCE_TRANSCODE") == "1"
                    native = [t for t in lines if not force and t.profile == profile(t.index ^ 1)]
                    mismatches = sum(len(t.mismatches.intersection(times)) for t in native)
                    print("Native relay changed pictures", mismatches, "ports", len(native))
                    passed = (fps*.995 <= source_rate <= fps*1.005
                              and mismatches == 0 and min(measured) == len(times) and worst_p95 < 500 and worst_gap < 200
                              and lowest_rate >= fps*.995 and not any(t.duplicates for t in lines))
                    if disruption:
                        # Independent recovery test. Never count it as a steady-rate run.
                        head = list(times)[:2*fps]
                        tail = list(times)[-2*fps:]
                        counts = [(sum(ts in t.arrivals for ts in head), sum(ts in t.arrivals for ts in tail))
                                  for t in lines]
                        print("RECOVERY windows", counts)
                        good = sum(min(pair) >= .9*len(head) for pair in counts)
                        print("RECOVERY", disruption, "before_and_after", good, "/", PORTS)
                        passed = triggered and good == PORTS and not any(t.duplicates for t in lines)
                    print("sent per port", sent, "minimum received", min(t.frames for t in lines))
                    ending = True
                    for t in lines:
                        t.proc.stdin.write(b"END\n")
            if gw.poll() is not None:
                check(ending or gw.returncode == 0, "gateway failed")
                if released == PORTS:
                    break
        check(ending and len(lines) == released == PORTS, "not all lines released")
        if samples:
            voice_gap = collect()
            print("AUDIO source_gap_ms", round(voice_gap*1000,1))
            good = sum(t.measure_audio(begin+10, seconds) for t in lines)
            print("AUDIO checks", good, "/", len(lines))
        if limit:
            check(good == len(lines), "incomplete or crossed audio")
            check(gw.poll() == 0, "gateway failed")
            # Explicitly separate audio under saturation from HD acceptance.
            live = [t for t, n in zip(lines, measured) if n >= .9*len(times)]
            print("BUDGET video", len(live), "of", PORTS, "slots", limit)
            for t in live:
                t.verify()
            check(len(live) == limit, "video slots not sustained")
            print("PASS voice continuity", PORTS, "ports", limit, "conversions")
            return
        histories = [t.verify() if t.frames >= 5 else [] for t in lines]
        check(not samples or good == len(lines), "incomplete or crossed audio")
        check(gw.poll() == 0, "gateway failed")
        check(all(histories), "missing camera")
        if disruption == "audio":
            converted = [seq for t, seq in zip(lines, histories) if t not in native]
            restored = sum(360 in seq and 540 in seq[seq.index(360)+1:] and seq[-1] == 720
                           for seq in converted)
            print("ADAPTIVE recovered", restored, "/", len(converted))
            check(converted and restored == len(converted), "incomplete decoded recovery to HD")
            check(mismatches == 0 and all(set(histories[t.index]) == {720} for t in native),
                  "native picture altered during recovery")
        if disruption:
            check(passed, "camera recovery failed")
            print("PASS recovery", disruption, PORTS, "ports with audio")
            return
        check(all(set(seq)=={720} for seq in histories), "adaptive delivery, not sustained HD")
        check(passed, "insufficient HD throughput or excessive latency")
        received = sum(t.frames for t in lines)
        print(f"PASS {PORTS} H.323 ports {MODE} 1280x720 {fps} fps input, {received}/{sum(sent-t.offset for t in lines)}"
              " returned frames, verified opposite camera on every port, all released")


if __name__ == "__main__":
    run(sys.argv[1], int(sys.argv[2]) if len(sys.argv) > 2 else 5)
