# SPDX-License-Identifier: Apache-2.0
"""Accept dial-out only on the gateway's pinned loopback SIP connection."""
import ipaddress
import re
import secrets
import time

from bridge import AUDIO, audio_lines, LOCAL, PROFILES, SIP, branch, parse

VIDEO_PT = {"baseline": 97, "high": 98, "hevc": 99}


def reply(h, status, tag, body=""):
    to = h["to"]
    if tag and ";tag=" not in to:
        to += ";tag=" + tag
    lines = ["SIP/2.0 " + status, "Via: " + h["via"], "From: " + h["from"],
             "To: " + to, "Call-ID: " + h["call-id"], "CSeq: " + h["cseq"]]
    if body:
        lines += ["Contact: <sip:h323@127.0.0.1:5070>", "Content-Type: application/sdp"]
    return "\r\n".join(lines + [f"Content-Length: {len(body)}", "", body]).encode("ascii")


class Dial:
    def __init__(self, trunk, request, h, body, peers):
        self.socket, self.h = trunk, h
        self.id = h["call-id"]
        self.tag = secrets.token_hex(12)
        self.answered = self.connected = self.done = False
        self.last = reply(h, "100 Trying", "")
        self.retry_at = float("inf")
        dest = re.fullmatch(r"INVITE sip:([0-9]{1,15})@([0-9.]+) SIP/2.0", request)
        origin = re.search(r"<sip:([0-9]{1,15})@127\.0\.0\.1:5068>", h["from"])
        if not dest or not origin or dest[2] not in peers:
            raise PermissionError
        self.number, self.peer = dest.groups()
        rule = peers[self.peer]
        ip = ipaddress.IPv4Address(self.peer)
        if (not ip.is_private or origin[1] not in rule["numbers"]
                or self.number not in rule.get("dial", ())):
            raise PermissionError
        self.uri = origin[0][1:-1]
        self.profile = rule["profile"]
        self.audio = rule["audio"]
        self.pts = (AUDIO[self.audio][0], VIDEO_PT[self.profile])
        video, fmt = PROFILES[self.profile]
        parts = body.split("\r\nm=")
        if (len(parts) != 3 or "c=IN IP4 " + LOCAL not in parts[0].splitlines()
                or h.get("content-type") != "application/sdp"):
            raise ValueError
        self.ports = []
        for i, block in enumerate(parts[1:]):
            line, *attrs = block.splitlines()
            kind, pt, codec = ("video", self.pts[1], video) if i else ("audio", self.pts[0], AUDIO[self.audio][1])
            m = re.fullmatch(kind + r" ([0-9]{1,5}) RTP/AVP ([0-9 ]+)", line)
            if (not m or str(pt) not in m[2].split() or not 1024 <= int(m[1]) <= 65535
                    or int(m[1]) in self.ports + [5068, 5070]
                    or f"a=rtpmap:{pt} {codec}" not in attrs or "a=sendrecv" not in attrs
                    or any(a.startswith("c=") for a in attrs)
                    or i and f"a=fmtp:{pt} {fmt}" not in attrs):
                raise ValueError
            if not i and AUDIO[self.audio][2] and f"a=fmtp:{pt} {AUDIO[self.audio][2]}" not in attrs:
                raise ValueError
            self.ports.append(int(m[1]))

    def send(self):
        self.socket.sendto(self.last, SIP)

    def accept(self, sockets):
        if self.answered or self.done:
            return
        pt = self.pts[1]
        video, fmt = PROFILES[self.profile]
        body = "\r\n".join(["v=0", f"o=- {secrets.randbits(52)} 1 IN IP4 {LOCAL}",
                            "s=Tayga", "c=IN IP4 " + LOCAL, "t=0 0",
                            *audio_lines(sockets[0].getsockname()[1], self.audio),
                            f"m=video {sockets[1].getsockname()[1]} RTP/AVP {pt}",
                            f"a=rtpmap:{pt} {video}", f"a=fmtp:{pt} {fmt}", "a=sendrecv", ""])
        self.last = reply(self.h, "200 OK", self.tag, body)
        self.answered = True
        self.retry_at = time.monotonic() + .5
        self.send()

    def recv(self):
        data, _ = self.socket.recvfrom(32768)
        request, h, _ = parse(data)
        if self.done or h.get("call-id") != self.id:
            return
        if request.startswith("INVITE "):
            self.send()
        elif request.startswith("CANCEL ") and not self.answered:
            self.socket.sendto(reply(h, "200 OK", self.tag), SIP)
            self.last = reply(self.h, "487 Request Terminated", self.tag)
            self.send()
            self.done = True
            return "END"
        elif ";tag=" + self.tag in h.get("to", "") and self.answered:
            if request.startswith("ACK ") and not self.connected:
                self.retry_at = float("inf")
                self.connected = True
                return self.ports, None
            if request.startswith("BYE "):
                self.socket.sendto(reply(h, "200 OK", self.tag), SIP)
                self.done = True
                return "END"

    def close(self):
        if self.done:
            return
        self.done = True
        if not self.answered:
            self.last = reply(self.h, "480 Temporarily Unavailable", self.tag)
            self.send()
            return
        lines = [f"BYE {self.uri} SIP/2.0", "Via: SIP/2.0/UDP 127.0.0.1:5070;branch=" + branch(),
                 "Max-Forwards: 1", "From: " + self.h["to"] + ";tag=" + self.tag,
                 "To: " + self.h["from"], "Call-ID: " + self.id, "CSeq: 1 BYE",
                 "Content-Length: 0", "", ""]
        self.socket.sendto("\r\n".join(lines).encode("ascii"), SIP)
