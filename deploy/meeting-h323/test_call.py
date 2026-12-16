#!/usr/bin/env python3
"""Exercise H.323 on loopback with a SIP fixture or the Tayga gateway/SFU."""
import argparse
import os
from pathlib import Path
import re
import socket
import struct
import subprocess
import sys
import tempfile
import time

CONFIGURE = str(Path(__file__).with_name("configure.sh").resolve())
LOCAL = "127.0.0.1"
TERMINAL = "127.0.0.2"
SIP = (LOCAL, 5068)
TRUNK = (LOCAL, 5070)


class Station:
    def __init__(self, base, name, addr, peer, *, codec=None):
        self.home = base / name
        env = dict(os.environ, TAYGA_H323_BIND=addr, TAYGA_H323_PEER=peer,
                   TAYGA_H323_NUMBERS="7001")
        subprocess.run(["sh", CONFIGURE, str(self.home)], env=env, check=True)
        if codec:
            modules = self.home / "modules.conf"
            lines = [s for s in modules.read_text().splitlines() if "pjsip" not in s]
            lines.extend(["require=res_clioriginate.so", "require=app_echo.so"])
            modules.write_text("\n".join(lines) + "\n")
            (self.home / "rtp.conf").write_text("[general]\nrtpstart=22000\nrtpend=22099\nicesupport=no\n")
            (self.home / "ooh323.conf").write_text(f"""
[general]
bindaddr={addr}
port=1720
h323id=trusted-terminal
e164=7300
gatekeeper=DISABLE
context=reject
faststart=yes
h245tunneling=yes
disallow=all
allow={codec}
directmedia=no
directrtpsetup=no
logfile={self.home}/log/h323.log

[edge]
type=peer
ip={peer}
port=1720
disallow=all
allow={codec}
directmedia=no
directrtpsetup=no
""")
        self.args = ["asterisk", "-C", str(self.home / "asterisk.conf")]
        self.log = self.home / "station.log"

    def start(self):
        with self.log.open("wb") as out:
            self.process = subprocess.Popen(self.args + ["-f", "-n", "-vvv"],
                                            stdout=out, stderr=out, cwd=self.home)
        for _ in range(250):
            if self.process.poll() is not None:
                break
            if "Asterisk Ready." in self.log.read_text():
                return
            time.sleep(.1)
        raise RuntimeError(f"{self.home.name} not ready")

    def cli(self, cmd):
        return subprocess.check_output(self.args + ["-rx", cmd], stderr=subprocess.STDOUT,
                                       timeout=8, text=True)

    def close(self):
        if hasattr(self, "process") and self.process.poll() is None:
            try:
                self.cli("core stop now")
                self.process.wait(timeout=4)
            except (subprocess.SubprocessError, OSError):
                self.process.kill()
                self.process.wait()


def receive(sock, timeout):
    sock.settimeout(timeout)
    data, address = sock.recvfrom(65535)
    assert address == TRUNK, address
    first, _, body = data.decode().partition("\r\n\r\n")
    lines = first.split("\r\n")
    h = {}
    for line in lines[1:]:
        key, val = line.split(":", 1)
        h[key.lower()] = val.strip()
    return lines[0], h, body


def request(sock, lines, body=""):
    buf = "\r\n".join(lines + [f"Content-Length: {len(body)}", "", body])
    sock.sendto(buf.encode(), TRUNK)


def call(caller, sock, pt, *, terminal_hangs_up=False):
    codec = {8: "PCMA", 0: "PCMU"}[pt]
    caller.cli("channel originate OOH323/7001@edge application Echo")
    line, h, body = receive(sock, 8)
    assert line == "INVITE sip:7001@127.0.0.1:5068 SIP/2.0", line
    assert "c=IN IP4 127.0.0.1\r\n" in body, body
    audio = re.search(r"m=audio (\d+) RTP/AVP ([0-9 ]+)", body)
    assert audio and str(pt) in audio[2].split() and "m=video" not in body, body
    target = (LOCAL, int(audio[1]))
    assert 20000 <= target[1] <= 20199, target
    assert h["via"].startswith("SIP/2.0/UDP 127.0.0.1:5070"), h["via"]
    print(f"PASS H.323 dial 7001 -> {line}, negotiated {codec}, media {target[0]}:{target[1]}")
    tag = h["to"] + ";tag=localtest"
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as rtp:
        rtp.bind((LOCAL, 0))
        port = rtp.getsockname()[1]
        answer = "\r\n".join(["v=0", "o=test 3 3 IN IP4 127.0.0.1", "s=Bridge test",
                              "c=IN IP4 127.0.0.1", "t=0 0", f"m=audio {port} RTP/AVP {pt}",
                              f"a=rtpmap:{pt} {codec}/8000", "a=sendrecv", "a=ptime:20", ""])
        request(sock, ["SIP/2.0 200 OK", "Via: " + h["via"], "From: " + h["from"],
                       "To: " + tag, "Call-ID: " + h["call-id"], "CSeq: " + h["cseq"],
                       "Contact: <sip:7001@127.0.0.1:5068>", "Content-Type: application/sdp"], answer)
        ack, _, _ = receive(sock, 4)
        assert ack.startswith("ACK "), ack
        # The far end is app_echo on a separate H.323 stack. Returned RTP
        # proves both directions, including G.711 translation if required.
        rtp.settimeout(.019)
        packets = 0
        for seq in range(180):
            payload = bytes([0xA5, 0x25] * 80)
            frame = struct.pack("!BBHII", 128, pt, seq, seq * 160, 1517) + payload
            rtp.sendto(frame, target)
            try:
                packet, addr = rtp.recvfrom(2048)
            except socket.timeout:
                continue
            assert addr == target
            assert (packet[1] & 127) == pt, packet[:2]
            if len(packet) == 172 and packet[12:] == payload:
                packets += 1
            if packets >= 10:
                break
            time.sleep(.01)
        assert packets >= 10, ("echoed packets", packets)
        print(f"PASS {codec}/8000: {packets} bidirectional RTP packets through H.323 Echo")
        if terminal_hangs_up:
            caller.cli("channel request hangup all")
            bye, b, _ = receive(sock, 4)
            assert bye.startswith("BYE ") and h["call-id"] == b["call-id"], bye
            request(sock, ["SIP/2.0 200 OK", "Via: " + b["via"], "From: " + b["from"],
                           "To: " + b["to"], "Call-ID: " + b["call-id"], "CSeq: " + b["cseq"]])
            wait_idle(caller)
            print("PASS H.323 hangup triggered SIP BYE")
            return
        contact = re.search(r"<([^>]+)>", h["contact"])[1]
        request(sock, [f"BYE {contact} SIP/2.0",
                       f"Via: SIP/2.0/UDP 127.0.0.1:5068;branch=z9hG4bK-closed{pt}",
                       "Max-Forwards: 70", "From: " + tag, "To: " + h["from"],
                       "Call-ID: " + h["call-id"], "CSeq: 82 BYE"])
        reply, _, _ = receive(sock, 4)
        assert reply.startswith("SIP/2.0 200"), reply
        wait_idle(caller)
        print("PASS SIP BYE released H.323 terminal")


def wait_idle(station, *, check_trunk=False):
    for _ in range(50):
        if re.search(r"(?m)^0 active channels", station.cli("core show channels")):
            if not check_trunk or re.search(r"InUse:\s+0\b", station.cli("ooh323 show user trusted-terminal")):
                return
        time.sleep(.1)
    raise RuntimeError("channels not released")


def sfu_call(base, executable, gateway, caller):
    # This binary is built from internal/meetinggateway on the host. It
    # creates an in-process room, a real media server and a second participant.
    log = base / "sfu.log"
    env = dict(os.environ, TAYGA_TEST_H323="1", TAYGA_TEST_MEETING_MEDIA="1")
    args = [executable, "-test.v", "-test.run", "^TestSIPH323Echo$", "-test.timeout", "85s"]
    with log.open("wb") as out, subprocess.Popen(args, stdout=out, stderr=out, env=env, cwd=base) as proc:
        try:
            for _ in range(300):
                if proc.poll() is not None:
                    raise RuntimeError("Go fixture exited before starting")
                if "GATEWAY_READY" in log.read_text():
                    break
                time.sleep(.1)
            else:
                raise RuntimeError("SIP server not ready")
            caller.cli("channel originate OOH323/7001@edge application Echo")
            if proc.wait(timeout=35) or "--- PASS: TestSIPH323Echo" not in log.read_text():
                raise RuntimeError("end-to-end echo failed")
            wait_idle(caller)
            wait_idle(gateway, check_trunk=True)
            print("PASS SFU released the H.323 call")
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait()
            print(log.read_text())


def busy(caller, gateway, sock):
    caller.cli("channel originate OOH323/7001@edge application Echo")
    line, h, _ = receive(sock, 8)
    assert line == "INVITE sip:7001@127.0.0.1:5068 SIP/2.0", line
    request(sock, ["SIP/2.0 486 Busy Here", "Via: " + h["via"], "From: " + h["from"],
                   "To: " + h["to"] + ";tag=busy", "Call-ID: " + h["call-id"], "CSeq: " + h["cseq"]])
    ack, response, _ = receive(sock, 4)
    assert ack.startswith("ACK ") and h["call-id"] == response["call-id"], ack
    wait_idle(caller)
    wait_idle(gateway, check_trunk=True)
    print("PASS SIP 486 returned ACK and released both H.323 channels")


def reject(caller, gateway, sock, number, reason):
    before = len(gateway.log.read_text())
    caller.cli(f"channel originate OOH323/{number}@edge application Echo")
    try:
        receive(sock, 1)
        raise AssertionError("unapproved call reached SIP side")
    except socket.timeout:
        wait_idle(caller)
        wait_idle(gateway, check_trunk=True)
        detail = gateway.log.read_text()[before:]
        assert reason in detail, detail
        print(f"PASS rejected {number} ({reason}), no SIP egress")


def test_config(base):
    for key, value in (("BIND", "0.0.0.0"), ("PEER", "127.0.0.1"),
                       ("PEER", "127.0.0.2\n[general]"), ("NUMBERS", "7001,7001"),
                       ("NUMBERS", ""), ("NUMBERS", "_X."), ("NUMBERS", "1,2\nexten")):
        env = dict(os.environ)
        env["TAYGA_H323_" + key] = value
        rc = subprocess.run(["sh", CONFIGURE, str(base / "bad")], env=env, capture_output=True)
        assert rc.returncode == 64, rc
    print("PASS refused invalid IPs, dial patterns, duplicates and extra directives")


def main():
    if not __debug__:
        sys.exit("assertions required")
    parser = argparse.ArgumentParser()
    parser.add_argument("--sfu", type=Path, help="run the Go gateway/SFU test binary")
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as where, socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
        base = Path(where)
        test_config(base)
        gateway = Station(base, "gateway", LOCAL, TERMINAL)
        stations = []

        def start(station):
            stations.append(station)
            station.start()
            assert "OOH323" in station.cli("core show channeltypes")
            return station

        try:
            start(gateway)
            assert "PJSIP" in gateway.cli("core show channeltypes")
            caller = start(Station(base, "caller", TERMINAL, LOCAL, codec="alaw"))
            if args.sfu:
                sfu_call(base, str(args.sfu.resolve()), gateway, caller)
                return
            sock.bind(SIP)
            call(caller, sock, 8)
            wait_idle(gateway, check_trunk=True)
            caller.close()
            caller = start(Station(base, "ulaw", TERMINAL, LOCAL, codec="ulaw"))
            call(caller, sock, 0, terminal_hangs_up=True)
            wait_idle(gateway, check_trunk=True)
            busy(caller, gateway, sock)
            reject(caller, gateway, sock, "7002", "7002")
            outsider = start(Station(base, "outsider", "127.0.0.3", LOCAL, codec="alaw"))
            reject(outsider, gateway, sock, "7001", "Unacceptable ip 127.0.0.3")
        except Exception:
            for station in stations:
                print(station.home.name, station.log.read_text()[-2700:])
                hlog = station.home / "log/h323.log"
                if hlog.exists():
                    print(hlog.read_text()[-1200:])
            raise
        finally:
            for station in reversed(stations):
                station.close()


if __name__ == "__main__":
    main()
