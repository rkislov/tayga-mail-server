#!/usr/bin/env python3
# SPDX-License-Identifier: Apache-2.0
"""Check native and portable relay implementations over isolated loopback UDP."""
import socket
import selectors
import unittest
from contextlib import ExitStack
from unittest.mock import patch

import bridge


class RelayTest(unittest.TestCase):
    def exercise(self, native):
        with ExitStack() as stack:
            stack.enter_context(patch.object(bridge, "RELAY", native))

            def sock():
                return stack.enter_context(bridge.udp(bridge.LOCAL, 0))

            src, other, rx, tx, dst = (sock() for _ in range(5))
            dst.settimeout(0.1)
            packet = bytes.fromhex("80 e1 0001 00000001 00000002 65 12")
            invalid = [packet[:12], b"\x00"+packet[1:], packet[:1]+b"\x60"+packet[2:],
                       packet + bytes(8200)]
            other.sendto(packet, rx.getsockname())
            for data in invalid + [packet]:
                src.sendto(data, rx.getsockname())
            for _ in range(1 if native else len(invalid)+2):
                bridge.pump(rx, tx, src.getsockname(), dst.getsockname(), 97, 103)
            self.assertEqual(dst.recvfrom(1024), (packet[:1] + b"\xe7" + packet[2:], tx.getsockname()))
            with self.assertRaises(socket.timeout):
                dst.recvfrom(1024)
            if native:
                for _ in range(65):
                    src.sendto(packet, rx.getsockname())
                args = (rx.fileno(), tx.fileno(), b"127.0.0.1", src.getsockname()[1],
                        b"127.0.0.1", dst.getsockname()[1], 97, 103)
                self.assertEqual(native(*args), 64)
                self.assertEqual(native(*args), 1)
                self.assertEqual(native(*args), 0)

    def test_voice_route_change(self):
        self.assertIsNotNone(bridge.VOICE)
        with ExitStack() as stack:
            sel = stack.enter_context(selectors.DefaultSelector())
            terminal, gw, src, dst, gateway = [stack.enter_context(
                bridge.udp(bridge.LOCAL, 0)) for _ in range(5)]
            for s, name in [(terminal, "terminal"), (gw, "gateway")]:
                sel.register(s, selectors.EVENT_READ, (name, 0))
            relay = bridge.VoiceRelay(sel, terminal, gw, bridge.LOCAL)
            stack.callback(relay.stop)
            for s in (gateway, dst, src):
                s.settimeout(.5)
            routes = {(0, "TX"): (dst.getsockname()[1], 97),
                      (0, "RX"): (src.getsockname()[1], 98)}
            ports = [gateway.getsockname()[1]]
            relay.update(True, ports, routes, 0)
            self.assertIsNotNone(relay.thread)
            self.assertEqual(len(sel.get_map()), 0)
            packet = bytes.fromhex("80 80 0001 00000001 00000002") + bytes(160)
            gateway.sendto(packet, gw.getsockname())
            self.assertEqual(dst.recv(500), packet[:1]+bytes([225])+packet[2:])
            src.sendto(packet[:1]+bytes([226])+packet[2:], terminal.getsockname())
            self.assertEqual(gateway.recv(500), packet)
            prev = relay.thread
            routes[0, "TX"] = (src.getsockname()[1], 99)
            relay.update(True, ports, routes, 0)
            self.assertFalse(prev.is_alive())
            gateway.sendto(packet, gw.getsockname())
            self.assertEqual(src.recv(500), packet[:1]+bytes([227])+packet[2:])
            relay.update(False, ports, routes, 0)
            self.assertIsNone(relay.thread)
            self.assertEqual(len(sel.get_map()), 2)

    def test_native(self):
        self.assertIsNotNone(bridge.RELAY)
        self.exercise(bridge.RELAY)

    def test_portable(self):
        self.exercise(None)


if __name__ == "__main__":
    unittest.main()
