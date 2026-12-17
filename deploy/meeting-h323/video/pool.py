# SPDX-License-Identifier: Apache-2.0
"""Bounded H.225 listener and SIP response dispatcher for local H.323 workers."""
import contextlib
import json
import os
import re
import selectors
import signal
import socket
import threading
import time

from dial import Dial, reply

from bridge import AUDIO, PROFILE, PROFILES, SIP, TRUNK, address, call, parse, report, udp


def unique(items):
    result = {}
    for key, value in items:
        if key in result:
            raise ValueError("duplicate key")
        result[key] = value
    return result


def settings():
    capacity = int(os.getenv("TAYGA_H323_SLOTS", "2"))
    if not 1 <= capacity <= 50:
        raise ValueError("invalid pool size")
    config = json.loads(os.environ["TAYGA_H323_PEERS"], object_pairs_hook=unique)
    if not isinstance(config, dict) or not 1 <= len(config) <= 256:
        raise ValueError("expected a bounded terminal map")
    for peer, rule in config.items():
        address(peer)
        if not isinstance(rule, dict) or rule.keys() - {"numbers", "profile", "limit", "dial", "audio"}:
            raise ValueError("unexpected terminal option")
        numbers = rule.get("numbers")
        if (not isinstance(numbers, list) or not 1 <= len(numbers) <= 64
                or not all(isinstance(n, str) and re.fullmatch("[0-9]{1,15}", n) for n in numbers)
                or len(set(numbers)) != len(numbers)):
            raise ValueError("invalid numbers")
        targets = rule.get("dial", [])
        if (not isinstance(targets, list) or len(targets) > 50
                or not all(isinstance(n, str) and re.fullmatch("[0-9]{1,15}", n) for n in targets)
                or len(set(targets)) != len(targets)):
            raise ValueError("invalid dial-out targets")
        if rule.setdefault("audio", "pcmu") not in AUDIO:
            raise ValueError("invalid audio profile")
        profile = rule.setdefault("profile", PROFILE)
        limit = rule.setdefault("limit", 1)
        if (not isinstance(profile, str) or profile not in PROFILES
                or type(limit) is not int or not 1 <= limit <= capacity):
            raise ValueError("invalid terminal profile or limit")
    return capacity, config


class Line:
    """Datagram queue owned by one dialog. No extra publicly reachable SIP ports."""

    def __init__(self, trunk, peer):
        self.trunk = trunk
        self.peer = peer
        self.rx, self.tx = socket.socketpair(type=socket.SOCK_DGRAM)
        self.tx.setblocking(False)
        self.id = None

    def fileno(self):
        return self.rx.fileno()

    def recvfrom(self, size):
        return self.rx.recv(size), SIP

    def sendto(self, data, dst):
        method, headers, _ = parse(data)
        key = headers["call-id"]
        if self.id is None and method.startswith("INVITE "):
            self.id = key
        if key != self.id or dst != SIP:
            raise ValueError("unexpected SIP dialog")
        return self.trunk.sendto(data, dst)

    def close(self):
        self.tx.close()
        self.rx.close()


class Pool:
    def __init__(self, bind, trunk, capacity, peers):
        self.bind = bind
        self.trunk = trunk
        self.peers = peers
        self.slots = [None] * capacity
        self.stopping = threading.Event()
        self.finished = {}

    def run(self, number, line, conn, rule):
        try:
            with conn:
                call(self.bind, line.peer, rule["numbers"], trunk=line, slot=number,
                     signal=conn, profile=rule["profile"], audio=rule["audio"], stopping=self.stopping)
        except (OSError, RuntimeError, ValueError):
            report("LINE_FAILED", number)

    def admit(self, conn, peer):
        rule = self.peers.get(peer)
        if (not rule or None not in self.slots
                or sum(s is not None and s[0].peer == peer for s in self.slots) >= rule["limit"]):
            conn.close()
            report("LINE_DENIED")
            return
        number = self.slots.index(None)
        line = None
        try:
            # PTLib expects non-blocking sockets. pass_fds shares only this
            # connection with the matching child, never the public listener.
            conn.setblocking(False)
            line = Line(self.trunk, peer)
            worker = threading.Thread(target=self.run, args=(number, line, conn, rule))
            worker.start()
            self.slots[number] = (line, worker)
            report("LINE_ACTIVE", number)
        except (OSError, RuntimeError):
            conn.close()
            if line:
                line.close()
            report("LINE_FAILED", number)

    def run_dial(self, number, line, dial):
        try:
            call(self.bind, line.peer, (), trunk=line, slot=number, dial=dial,
                 profile=dial.profile, audio=dial.audio, stopping=self.stopping)
        except (OSError, RuntimeError, ValueError):
            report("DIAL_FAILED", number)
        finally:
            dial.close()

    def start_dial(self, request, h, body):
        if not all(h.get(k) for k in ("via", "from", "to", "cseq")):
            return
        if h["call-id"] in self.finished:
            self.trunk.sendto(reply(h, "481 Call Does Not Exist", ""), SIP)
            return
        line = None
        try:
            dial = Dial(self.trunk, request, h, body, self.peers)
            if (None not in self.slots or sum(s is not None and s[0].peer == dial.peer
                    for s in self.slots) >= self.peers[dial.peer]["limit"]):
                self.trunk.sendto(reply(h, "486 Busy Here", ""), SIP)
                return
            number = self.slots.index(None)
            line = Line(self.trunk, dial.peer)
            line.id = dial.id
            dial.socket = line
            dial.send()
            worker = threading.Thread(target=self.run_dial, args=(number, line, dial))
            worker.start()
            self.slots[number] = (line, worker)
            report("DIAL_ACTIVE", number)
            return
        except PermissionError:
            status = "403 Forbidden"
        except ValueError:
            status = "488 Not Acceptable Here"
        except (OSError, RuntimeError):
            status = "503 Service Unavailable"
        if line:
            line.close()
        self.trunk.sendto(reply(h, status, ""), SIP)

    def dispatch(self):
        data, src = self.trunk.recvfrom(32768)
        if src != SIP:
            return
        try:
            request, fields, body = parse(data)
        except ValueError:
            return
        key = fields.get("call-id")
        if not key:
            return
        for slot in self.slots:
            if slot and slot[0].id == key:
                try:
                    slot[0].tx.send(data)
                except BlockingIOError:
                    pass  # SIP retransmission stays on its own dialog
                return

        if request.startswith("INVITE "):
            self.start_dial(request, fields, body)

    def collect(self, wait=False):
        now = time.monotonic()
        while self.finished and (len(self.finished) > 4096 or next(iter(self.finished.values())) <= now):
            self.finished.pop(next(iter(self.finished)))
        for number, slot in enumerate(self.slots):
            if slot and (wait or not slot[1].is_alive()):
                line, worker = slot
                worker.join()
                if line.id:
                    self.finished[line.id] = now + 35
                line.close()
                self.slots[number] = None
                report("LINE_RELEASED", number)


def serve(bind):
    try:
        capacity, peers = settings()
    except (ValueError, TypeError):
        raise SystemExit("invalid H.323 terminal map") from None
    with contextlib.ExitStack() as stack:
        sel = stack.enter_context(selectors.DefaultSelector())
        trunk = stack.enter_context(udp(*TRUNK))
        listener = stack.enter_context(socket.socket())
        listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        listener.bind((bind, 1720))
        listener.listen(capacity)
        pool = Pool(bind, trunk, capacity, peers)
        for sig in (signal.SIGINT, signal.SIGTERM):
            signal.signal(sig, lambda *_: pool.stopping.set())
        sel.register(trunk, selectors.EVENT_READ)
        sel.register(listener, selectors.EVENT_READ)
        report("POOL_READY", capacity)
        try:
            while not pool.stopping.is_set():
                pool.collect()
                for key, _ in sel.select(0.1):
                    if key.fileobj is trunk:
                        pool.dispatch()
                    else:
                        conn, (ip, _) = listener.accept()
                        pool.admit(conn, ip)
        finally:
            pool.stopping.set()
            pool.collect(wait=True)
