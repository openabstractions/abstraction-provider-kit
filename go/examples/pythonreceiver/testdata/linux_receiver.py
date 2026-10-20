"""The Linux launcher of the Python receiver's cases: SO_PEERCRED admission on
an inherited listener (ruling 47, choice 16), as enginereceiver's
linux_receiver.cpp is for the C++ receiver. It creates, binds and listens on an
AF_UNIX socket in a new folder, starts probe.py with that descriptor as
oa-endpoint:<N>, closes its own copy, and calls the probe as its launcher and
from a forked stranger process.

  python3 -B linux_receiver.py

Each case prints PASS or FAIL; the exit status is the number of failures.
"""
import os
import socket
import struct
import subprocess
import sys
import tempfile
import time

failures = 0


def check(ok, name, detail=""):
    global failures
    print("%s %s %s" % ("PASS" if ok else "FAIL", name, detail), flush=True)
    failures += 0 if ok else 1


def dial(path):
    c = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    c.settimeout(10)
    c.connect(path)
    return c


def read_n(c, n):
    data = b""
    while len(data) < n:
        part = c.recv(n - len(data))
        if not part:
            raise EOFError("closed after %d of %d bytes" % (len(data), n))
        data += part
    return data


def read_word(c):
    return struct.unpack("!I", read_n(c, 4))[0]


def read_all(c):
    data = b""
    while True:
        part = c.recv(64)
        if not part:
            return data
        data += part


def exchange(path, request):
    with dial(path) as c:
        c.sendall(struct.pack("!I", len(request)) + request)
        return read_n(c, read_word(c))


def main():
    folder = tempfile.mkdtemp(prefix="oap")
    path = os.path.join(folder, "e.sock")
    listener = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    listener.bind(path)
    listener.listen(16)
    probe = os.path.join(os.path.dirname(os.path.abspath(__file__)), "probe.py")
    engine = subprocess.Popen([sys.executable, "-I", "-B", probe, "oa-endpoint:%d" % listener.fileno(), "300"],
                              pass_fds=(listener.fileno(),), stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    listener.close()  # the launcher keeps no listener once the engine holds it

    line = engine.stdout.readline().decode()
    check(line == "launcher %d\n" % os.getpid(), "launcher-pid", repr(line))
    check(exchange(path, b"hello") == b"echo:hello", "single-exchange")

    with dial(path) as c:
        c.sendall(struct.pack("!I", 0x80000000 | 5))
        ok = read_word(c) == 0x80000000
        c.sendall(b"first")
        h = read_word(c)
        ok = ok and bool(h & 0x80000000) and read_n(c, h & 0x3FFFFFFF) == b"echo:first"
        c.sendall(struct.pack("!I", 0x80000000 | 6) + b"second")
        h = read_word(c)
        ok = ok and bool(h & 0x80000000) and read_n(c, h & 0x3FFFFFFF) == b"echo:second"
        c.sendall(struct.pack("!I", 0xC0000000 | 3) + b"one")
        ok = ok and read_word(c) == 0x80000000
        check(ok, "session")
        check(ok and read_word(c) == 0xFFFFFFFF, "idle-marker")

    report_r, report_w = os.pipe()
    stranger = os.fork()
    if stranger == 0:
        os.close(report_r)
        seen = []
        for request in (struct.pack("!I", 5) + b"hello", struct.pack("!I", 0x80000005)):
            with dial(path) as s:
                s.sendall(request)
                seen.append(read_all(s).hex())
        os.write(report_w, " ".join(seen).encode())
        os._exit(0)
    os.close(report_w)
    seen = os.read(report_r, 128).decode()
    os.waitpid(stranger, 0)
    check(seen == "fffffffe0000 fffffffe0000", "stranger-refused", seen)

    with dial(path) as c:
        c.sendall(struct.pack("!I", (1 << 20) + 1))
        check(read_all(c) == b"", "oversize-header")

    check(exchange(path, b"count") == b"4", "handler-calls")

    # A stranger holding more idle connections than the 128 slots leaves the
    # launcher served (security review of 47.25, finding 2).
    ready_r, ready_w = os.pipe()
    release_r, release_w = os.pipe()
    flood = os.fork()
    if flood == 0:
        os.close(ready_r)
        os.close(release_w)
        held = []
        for _ in range(140 * 20):
            if len(held) == 140:
                break
            try:
                held.append(dial(path))
            except OSError:
                time.sleep(0.01)
        os.write(ready_w, b"%d" % len(held))
        os.read(release_r, 1)
        os._exit(0)
    os.close(ready_w)
    os.close(release_r)
    opened = os.read(ready_r, 16).decode()
    start = time.monotonic()
    answered = exchange(path, b"hello")
    check(opened == "140" and answered == b"echo:hello" and time.monotonic() - start < 3, "strangers-hold-no-slot",
          "%s connections, %r" % (opened, answered))
    os.close(release_w)
    os.waitpid(flood, 0)
    check(exchange(path, b"stop") == b"stopping", "stop")
    code = engine.wait(20)
    stderr = engine.stderr.read().decode()
    check(code == 0, "exit", str(code))
    check("refused peer %d" % stranger in stderr, "refusal-noted", repr(stderr))
    os.unlink(path)
    os.rmdir(folder)
    return failures


if __name__ == "__main__":
    sys.exit(main())
