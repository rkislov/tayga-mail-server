# SPDX-License-Identifier: Apache-2.0
"""Monitor the single slides floor of the local Tayga gateway over TCP/BFCP."""
import re
import socket
import struct
import time

HEADER = struct.Struct("!BBHIHH")


def check(ok):
    if not ok:
        raise ValueError("invalid conference floor")


def parameters(desc):
    line, *attrs = desc.splitlines()
    m = re.fullmatch(r"application ([0-9]{1,5}) TCP/BFCP \*", line)
    check(m and 1024 <= int(m[1]) <= 65535)
    check(all(a in attrs for a in ("a=setup:passive", "a=connection:new", "a=floorctrl:s-only",
                                   "a=floorid:1 mstrm:32", "a=bfcpver:1")))
    check(not any(a.startswith("c=") for a in attrs))

    def attr(name, maximum):
        values = [a.split(":", 1)[1] for a in attrs if a.startswith("a=" + name + ":")]
        check(len(values) == 1 and re.fullmatch("[0-9]{1,10}", values[0]))
        check(0 < int(values[0]) <= maximum)
        return int(values[0])

    return int(m[1]), attr("confid", 0xffffffff), attr("userid", 65535)


def attributes(data):
    while data:
        check(len(data) >= 4 and 2 <= data[1] <= len(data))
        yield data[0] >> 1, data[2:data[1]]
        data = data[(data[1]+3) & ~3:]


def granted(data):
    """Only a currently granted FloorRequestStatus for floor 1 is sufficient."""
    floor = False
    active = False
    for kind, value in attributes(data):
        if kind == 2:
            check(value == b"\x00\x01")
            floor = True
        if kind == 15:
            for field, info in attributes(value[2:]):
                if field == 17 and info[:2] == b"\x00\x01":
                    for key, status in attributes(info[2:]):
                        if key == 5:
                            check(len(status) == 2)
                            active = status[0] == 3
    check(floor)
    return active


class Floor:
    def __init__(self, stack, sel, port, conference, user):
        self.identity = conference, user
        self.buffer = b""
        self.state = "hello"
        self.deadline = time.monotonic() + 6
        self.sock = stack.enter_context(socket.create_connection(("127.0.0.1", port), timeout=1))
        sel.register(self.sock, 1, "floor")
        self.send(11, 1)

    def send(self, primitive, tx, data=b""):
        conference, user = self.identity
        self.sock.sendall(HEADER.pack(0x20, primitive, len(data)//4, conference, tx, user) + data)

    def receive(self):
        chunk = self.sock.recv(4096)
        if not chunk:
            raise ConnectionError("presentation control closed")
        self.buffer += chunk
        while len(self.buffer) >= HEADER.size:
            ver, kind, words, conf, tx, uid = HEADER.unpack_from(self.buffer)
            check(ver == 0x20 and words <= 1024 and (conf, uid) == self.identity)
            end = HEADER.size + words*4
            if len(self.buffer) < end:
                return
            data, self.buffer = self.buffer[HEADER.size:end], self.buffer[end:]
            if self.state == "hello":
                check(kind == 12 and tx == 1)
                self.send(7, 2, b"\x04\x04\x00\x01")
                self.state = "query"
            else:
                check(kind == 8 and tx == (2 if self.state == "query" else 0))
                self.state = "subscribed"
                self.deadline = float("inf")
                yield granted(data)
