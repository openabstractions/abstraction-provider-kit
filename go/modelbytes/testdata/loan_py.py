"""A Python engine receiving a loan (loan_conformance_windows_test.go), the
same lines as loan_c.c. argv: <modelbytes dir> <storage py dir> <rights py dir> <N>."""
import sys

sys.path[:0] = sys.argv[1:4]

import oa_model_bytes  # noqa: E402
from abstraction.storage import loan  # noqa: E402


def main():
    try:
        got = loan.receive_loan(int(sys.argv[4]), oa_model_bytes.HANDLE_OPS)
    except loan.ReceiveError as e:
        print("refused", e.word)
        return
    except loan.Refusal as e:
        print("refused", e.word)
        return
    with got:
        for p in got.document.parts:
            v = got.mapped(p.role)
            if v is None:
                continue
            k = min(16, len(v))
            print("part %s %d %s %s" % (p.role, len(v), bytes(v[:k]).hex(), bytes(v[len(v) - k:]).hex()))
            v.release()
    print("released")


main()
