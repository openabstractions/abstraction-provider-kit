"""A probe engine on abstraction.ipc.receiver for the receiver's tests, as
enginereceiver's probe.cpp is for the C++ receiver. It takes its endpoint as its
first argument, oa-endpoint:<N>, a session idle bound in milliseconds as an
optional second one and a call budget in milliseconds as an optional third one;
zero keeps a default. It writes "launcher <pid>" to stdout once the receiver
holds the endpoint.

Frames: "count" answers the number of handler calls before it, "stop" stops
serving, and any other request frame is answered "echo:" followed by the
frame. A one-way frame is counted. Every refusal and handler failure the
receiver notes goes to stderr. Exit 3 is a ReceiverError, 2 a usage error.
"""
import sys
import threading
from pathlib import Path

FLAT = Path(__file__).resolve().parents[5]
sys.path.insert(0, str(FLAT / "abstraction-identity" / "py"))

from abstraction.ipc.receiver import Receiver, ReceiverError  # noqa: E402


def main(argv):
    if len(argv) not in (2, 3, 4):
        print("usage: probe.py oa-endpoint:<N> [idle-ms [call-budget-ms]]", file=sys.stderr)
        return 2
    try:
        receiver = Receiver(argv[1], idle=int(argv[2]) / 1000 if len(argv) >= 3 else None,
                            call_budget=int(argv[3]) / 1000 if len(argv) == 4 else None,
                            log=lambda line: print(line, file=sys.stderr, flush=True))
    except ReceiverError as error:
        print(error, file=sys.stderr)
        return 3
    print("launcher %d" % receiver.launcher, flush=True)
    lock, calls = threading.Lock(), [0]

    def exchange(frame):
        with lock:
            before = calls[0]
            calls[0] += 1
        if frame == b"count":
            return str(before).encode()
        if frame == b"stop":
            receiver.stop()
            return b"stopping"
        return b"echo:" + frame

    def one_way(frame):
        with lock:
            calls[0] += 1

    try:
        receiver.serve(exchange, one_way)
    except ReceiverError as error:
        print(error, file=sys.stderr)
        return 3
    finally:
        receiver.close()
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
