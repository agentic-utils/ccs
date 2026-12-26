import json
import socket
import unittest

from fake_claude import Claude


class ParentTest(unittest.TestCase):
    def test_delivery(self):
        parent = Claude.__new__(Claude)
        messages = []
        parent.message = messages.append
        sender, peer = socket.socketpair()
        with sender, peer:
            sender.sendall(b'{"type":"auth"}\n' + json.dumps({
                "type": "user", "message": {"content": "<cross-session-message>handover</cross-session-message>"}
            }).encode() + b'\n')
            sender.shutdown(socket.SHUT_WR)
            parent.receive(peer)
        self.assertEqual(messages, ["<cross-session-message>handover</cross-session-message>"])

    def test_plain_commands_are_ignored(self):
        parent = Claude.__new__(Claude)
        parent.message = self.fail
        sender, peer = socket.socketpair()
        with sender, peer:
            sender.sendall(b'{"type":"user","message":{"content":"!echo unsafe"}}\n')
            sender.shutdown(socket.SHUT_WR)
            parent.receive(peer)
