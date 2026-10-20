"""A Python engine waiting on a promised role (wait_part_windows_test.go),
the same lines as wait_part_c.c. argv: <modelbytes dir> <storage py dir>
<rights py dir> <N>."""
import sys

sys.path[:0] = sys.argv[1:4]

import oa_model_bytes  # noqa: E402
from abstraction.storage import lend2  # noqa: E402


class Naming:
    """The runtime's handle primitives, naming each ready pipe read."""

    def __getattr__(self, name):
        return getattr(oa_model_bytes.HANDLE_OPS, name)

    def read_document(self, handle, limit):
        if limit == 1:
            print("reading", handle, flush=True)
        return oa_model_bytes.HANDLE_OPS.read_document(handle, limit)


def main():
    try:
        got = lend2.receive_loan(int(sys.argv[4]), Naming())
    except (lend2.ReceiveError, lend2.Refusal) as e:
        print("refused", e.word)
        return
    with got:
        try:
            rc = 1 if got.wait_part("weights") else 0
        except lend2.ReceiveError:
            rc = -1
        print("wait", rc, flush=True)
    print("released")


main()
