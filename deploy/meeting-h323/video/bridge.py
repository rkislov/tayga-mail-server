#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Bridge inbound H.323 calls to the local Tayga SIP trunk."""
import argparse
import contextlib
import ipaddress
import os
import re
import secrets
import selectors
import socket
import subprocess
import threading
import time

from floor import Floor, parameters

LOCAL = "127.0.0.1"
SIP = (LOCAL, 5068)
TRUNK = (LOCAL, 5070)
PT = (0, 96, 97)
BASE = 24000
PROFILES = {
    "baseline": ("H264/90000", "packetization-mode=1;profile-level-id=42e01f"),
    "high": ("H264/90000", "packetization-mode=1;profile-level-id=64001f"),
    "hevc": ("H265/90000", "profile-id=1;level-id=93;tier-flag=0"),
}
PROFILE = os.getenv("TAYGA_H323_PROFILE", "baseline")


_report_lock = threading.Lock()


def report(*parts):
    # A worker and the listener can log at the same time. In unbuffered mode
    # print() writes each argument and the newline separately.
    with _report_lock:
        print(*parts, flush=True)


def address(value):
    ip = ipaddress.IPv4Address(value)
    if ip.is_unspecified or ip.is_multicast or ip.is_reserved or ip.is_link_local:
        raise ValueError("unicast IPv4 address required")
    return str(ip)


def udp(ip, port):
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    sock.bind((ip, port))
    return sock


def offer(ports, profile=PROFILE):
    codec, fmtp = PROFILES[profile]
    lines = ["v=0", f"o=- {secrets.randbits(52)} 1 IN IP4 {LOCAL}", "s=Tayga",
             "c=IN IP4 " + LOCAL, "t=0 0", f"m=audio {ports[0]} RTP/AVP 0",
             "a=rtpmap:0 PCMU/8000", "a=ptime:20", "a=sendrecv"]
    for i, pt in enumerate(PT[1:], 1):
        lines += [f"m=video {ports[i]} RTP/AVP {pt}", f"a=rtpmap:{pt} {codec}",
                  f"a=fmtp:{pt} {fmtp}"]
        lines += ["a=sendrecv"] if i == 1 else ["a=content:slides", "a=label:32", "a=recvonly"]
    lines += ["m=application 9 TCP/BFCP *", "a=setup:active", "a=connection:new",
              "a=floorctrl:c-only", "a=bfcpver:1"]
    return "\r\n".join(lines + [""])


def answer(body, profile=PROFILE):
    video, fmtp = PROFILES[profile]
    parts = body.split("\r\nm=")
    if len(parts) != 5 or "c=IN IP4 127.0.0.1" not in parts[0].splitlines():
        raise ValueError("missing media")
    ports = []
    for i, desc in enumerate(parts[1:4]):
        line, *attrs = desc.splitlines()
        pt = PT[i]
        media = "video" if i else "audio"
        codec = video if i else "PCMU/8000"
        m = re.fullmatch(rf"{media} ([0-9]{{1,5}}) RTP/AVP {pt}", line)
        if not m or [a for a in attrs if a.startswith("a=rtpmap:")] != [f"a=rtpmap:{pt} {codec}"]:
            raise ValueError("unsupported codec")
        if any(a.startswith("c=") and a != "c=IN IP4 127.0.0.1" for a in attrs):
            raise ValueError("unexpected address")
        if i and [a for a in attrs if a.startswith("a=fmtp:")] != [f"a=fmtp:{pt} {fmtp}"]:
            raise ValueError("wrong video profile or packetization")
        if ("a=content:slides" in attrs) != (i == 2):
            raise ValueError("wrong stream role")
        if i == 2 and "a=label:32" not in attrs:
            raise ValueError("unlabelled presentation")
        if ("a=sendonly" if i == 2 else "a=sendrecv") not in attrs:
            raise ValueError("wrong direction")
        port = int(m[1])
        if not 1024 <= port <= 65535 or port in ports or port in (5068, 5070):
            raise ValueError("invalid RTP port")
        ports.append(port)
    return ports, parameters(parts[4])


def parse(data):
    message, _, body = data.decode("ascii").partition("\r\n\r\n")
    line, *headers = message.split("\r\n")
    fields = {}
    for header in headers:
        key, value = header.split(":", 1)
        fields[key.lower()] = value.strip()
    return line, fields, body


def branch():
    return "z9hG4bK" + secrets.token_hex(12)


class Dialog:
    def __init__(self, sock, number, profile=PROFILE):
        self.profile = profile
        self.socket = sock
        self.id = secrets.token_hex(16) + "@127.0.0.1"
        self.origin = "<sip:h323@127.0.0.1:5070>;tag=" + secrets.token_hex(8)
        self.uri = f"sip:{number}@127.0.0.1:5068"
        self.target = "<" + self.uri + ">"
        self.initial = branch()
        self.connected = False
        self.pending = True
        self.retry = 0

    def send(self, lines, body=""):
        data = "\r\n".join(lines + [f"Content-Length: {len(body)}", "", body]).encode("ascii")
        self.socket.sendto(data, SIP)
        return data

    def request(self, method, body="", target=None, new=True):
        token = branch() if new else self.initial
        seq = 2 if method == "BYE" else 1
        lines = [f"{method} {self.uri} SIP/2.0",
                 "Via: SIP/2.0/UDP 127.0.0.1:5070;branch=" + token + ";rport",
                 "Max-Forwards: 1", "From: " + self.origin, "To: " + (target or self.target),
                 "Call-ID: " + self.id, f"CSeq: {seq} {method}"]
        if body:
            lines += ["Contact: <sip:h323@127.0.0.1:5070>", "Content-Type: application/sdp"]
        return self.send(lines, body)

    def recv(self):
        data, src = self.socket.recvfrom(32768)
        if src != SIP:
            return None
        try:
            line, h, body = parse(data)
        except ValueError:
            return None
        if h.get("call-id") != self.id:
            return None
        if line.startswith("BYE ") and self.connected:
            if not all(k in h for k in ("via", "from", "to", "cseq")):
                return None
            self.send(["SIP/2.0 200 OK", "Via: " + h["via"], "From: " + h["from"],
                       "To: " + h["to"], "Call-ID: " + self.id, "CSeq: " + h["cseq"]])
            self.connected = False
            return "END"
        if not line.startswith("SIP/2.0 ") or h.get("cseq") != "1 INVITE" or not h.get("to"):
            return None
        status = line[8:].split(" ", 1)[0]
        if not re.fullmatch("[1-6][0-9][0-9]", status):
            return None
        if status.startswith("1"):
            return "WAIT"
        ok = status == "200"
        self.request("ACK", target=h["to"], new=ok)
        if not self.pending:
            return None
        self.pending = False
        if not ok:
            return "DENY"
        self.target = h["to"]
        self.connected = True
        try:
            return answer(body, self.profile)
        except ValueError:
            # The SIP leg may legitimately reject video if its encoder pool
            # is full. End this dialog, keep the line available for retry.
            report("VIDEO_UNAVAILABLE")
            return "DENY"

    def close(self):
        if self.pending:
            self.request("CANCEL", new=False)
        elif self.connected:
            self.request("BYE")


def forward(sock, target, pkt, src_pt, dst_pt):
    if 12 < len(pkt) <= 8192 and pkt[0] >> 6 == 2 and pkt[1] & 127 == src_pt:
        sock.sendto(pkt[:1] + bytes([(pkt[1] & 128) | dst_pt]) + pkt[2:], target)


def stop(p):
    p.stdin.close()
    try:
        p.wait(timeout=2)
    except subprocess.TimeoutExpired:
        p.kill()
        p.wait()
    finally:
        p.stdout.close()


def call(bind, peer, numbers, *, trunk=None, slot=0, signal=None, profile=PROFILE, stopping=None):
    base = BASE + 8*slot
    with contextlib.ExitStack() as stack:
        sel = stack.enter_context(selectors.DefaultSelector())

        def register(ip, port, name):
            sock = stack.enter_context(udp(ip, port))
            sel.register(sock, selectors.EVENT_READ, name)
            return sock

        if trunk is None:
            trunk = register(*TRUNK, "sip")
        else:
            sel.register(trunk, selectors.EVENT_READ, "sip")
        h323 = [register(bind, base + 2*i, ("terminal", i)) for i in range(3)]
        sip = [register(LOCAL, 25000 + 8*slot + 2*i, ("gateway", i)) for i in range(3)]
        args = ["tayga-h323-video", bind, peer, str(base), "listen"]
        fds = ()
        if signal is not None:
            fds = (signal.fileno(),)
            args.append(str(signal.fileno()))
        worker = subprocess.Popen(args, pass_fds=fds, env=dict(os.environ, TAYGA_H323_PROFILE=profile),
                                  stdin=subprocess.PIPE, stdout=subprocess.PIPE, bufsize=0)
        if signal is not None:
            signal.close()
        stack.callback(stop, worker)
        sel.register(worker.stdout, selectors.EVENT_READ, "control")
        dialog = None
        routes = {}
        ports = []
        floor = None
        sharing = requested = False
        connected = False
        deadline = float("inf") if signal is None else time.monotonic() + 10
        retry_at = float("inf")
        while time.monotonic() < deadline and not (stopping and stopping.is_set()):
            if floor and time.monotonic() > floor.deadline:
                sel.unregister(floor.sock)
                floor.sock.close()
                floor = None
                report("BFCP_TIMEOUT")
            if time.monotonic() >= retry_at:
                trunk.sendto(invite, SIP)
                delay = min(delay * 2, 4)
                retry_at = time.monotonic() + delay
            for key, _ in sel.select(.25):
                if key.data == "floor":
                    try:
                        for sharing in floor.receive():
                            report("BFCP", "GRANTED" if sharing else "IDLE")
                    except (ValueError, OSError):
                        sel.unregister(floor.sock)
                        floor.sock.close()
                        sharing = False
                        floor = None
                        report("BFCP_CLOSED")
                elif key.data == "control":
                    raw = worker.stdout.readline()
                    if not raw:
                        raise RuntimeError("H.323 process ended")
                    fields = raw.decode().strip().split()
                    if not fields:
                        continue
                    msg, *args = fields
                    if msg == "READY":
                        report("READY")
                    elif msg == "CALL":
                        if dialog is not None or args[0] not in numbers:
                            worker.stdin.write(b"DENY\n")
                            deadline = time.monotonic() + 2
                            continue
                        dialog = Dialog(trunk, args[0], profile)
                        stack.callback(dialog.close)
                        invite = dialog.request("INVITE", offer([s.getsockname()[1] for s in sip], profile), new=False)
                        delay = .5
                        retry_at = time.monotonic() + delay
                        deadline = time.monotonic() + 35
                    elif msg == "UP":
                        connected = True
                    elif msg == "END":
                        return
                    elif msg == "MEDIA":
                        index, direction, port, payload, session = args
                        routes[int(index), direction] = (int(port), int(payload))
                        report("CHANNEL", index, direction, "PT", payload, "session", session)
                    elif msg == "CLOSED":
                        index, direction = args
                        routes.pop((int(index), direction), None)
                        report("CLOSED", index, direction)
                    elif msg in ("TOKEN_REQUESTED", "NO_H239"):
                        report(msg)
                elif key.data == "sip":
                    if dialog is None:
                        trunk.recvfrom(32768)
                        continue
                    response = dialog.recv()
                    if response is None:
                        continue
                    retry_at = float("inf")
                    if response == "WAIT":
                        continue
                    if response in ("END", "DENY"):
                        connected = False
                        worker.stdin.write(response.encode() + b"\n")
                        deadline = time.monotonic() + 2
                    else:
                        ports, control = response
                        try:
                            floor = Floor(stack, sel, *control)
                        except OSError:
                            report("BFCP_UNAVAILABLE")
                        worker.stdin.write(b"OK\n")
                        deadline = time.monotonic() + 7200
                else:
                    source, i = key.data
                    packet, addr = key.fileobj.recvfrom(65535)
                    if not connected or not ports or (i == 2 and not sharing):
                        continue
                    if source == "gateway" and addr == (LOCAL, ports[i]) and (i, "TX") in routes:
                        port, pt = routes[i, "TX"]
                        forward(h323[i], (peer, port), packet, PT[i], pt)
                    elif source == "terminal" and i < 2 and (i, "RX") in routes:
                        port, pt = routes[i, "RX"]
                        if addr == (peer, port):
                            forward(sip[i], (LOCAL, ports[i]), packet, pt, PT[i])
                if connected and ports and (1, "TX") in routes and sharing and not requested:
                    worker.stdin.write(b"SHARE\n")
                    requested = True
                elif not sharing:
                    # A token grant may arrive after the floor was withdrawn.
                    requested = False
                    if routes.pop((2, "TX"), None) is not None:
                        worker.stdin.write(b"STOP\n")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--once", action="store_true", help="exit after a single call")
    args = parser.parse_args()
    if PROFILE not in PROFILES:
        raise SystemExit("unsupported video profile")
    bind = address(os.getenv("TAYGA_H323_BIND", LOCAL))
    if "TAYGA_H323_PEERS" in os.environ:
        from pool import serve
        if args.once or "TAYGA_H323_PEER" in os.environ or "TAYGA_H323_NUMBERS" in os.environ:
            raise SystemExit("pool requires its own explicit terminal settings")
        serve(bind)
        return
    peer = address(os.getenv("TAYGA_H323_PEER", LOCAL))
    numbers = os.getenv("TAYGA_H323_NUMBERS", "7001").split(",")
    if len(numbers) > 64 or len(set(numbers)) != len(numbers) or not all(
            re.fullmatch("[0-9]{1,15}", number) for number in numbers):
        raise SystemExit("invalid numbers")
    while True:
        call(bind, peer, numbers)
        if args.once:
            return


if __name__ == "__main__":
    main()
