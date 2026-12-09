#!/usr/bin/env python3
"""SIMULATED clamd — local validation only, NOT an antivirus. Answers `stream: OK` to every INSTREAM (zINSTREAM\\0, chunks
[uint32 BE length][bytes], 0-length terminator) and PONG to zPING. Loopback only. Env FAKE_CLAMD_LISTEN (default 127.0.0.1:43310)."""
import os, socketserver, struct, sys
host, port = os.environ.get("FAKE_CLAMD_LISTEN", "127.0.0.1:43310").rsplit(":", 1)
if host not in ("127.0.0.1", "::1", "localhost"):
    sys.exit("fake-clamd: refusing a non-loopback bind")

class H(socketserver.BaseRequestHandler):
    def handle(self):
        f = self.request.makefile("rb")
        cmd = b""
        while True:
            c = f.read(1)
            if not c or c in (b"\0", b"\n"):
                break
            cmd += c
        if cmd.endswith(b"PING"):
            self.request.sendall(b"PONG\0"); return
        if cmd.endswith(b"INSTREAM"):
            while True:
                hdr = f.read(4)
                if len(hdr) < 4:
                    return
                n = struct.unpack(">I", hdr)[0]
                if n == 0:
                    break
                f.read(n)
            self.request.sendall(b"stream: OK\0"); return
        self.request.sendall(b"UNKNOWN COMMAND\0")

class S(socketserver.ThreadingTCPServer):
    allow_reuse_address = True
sys.stderr.write("fake-clamd: SIMULATED clamd on %s:%s (not an antivirus)\n" % (host, port))
S((host, int(port)), H).serve_forever()
