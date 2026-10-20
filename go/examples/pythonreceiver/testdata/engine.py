"""A Python stand-in engine on serve_provider (44.13) with OA's generated
speech@1 dispatcher. It takes --endpoint oa-endpoint:<N>, as an engine
package's arguments give it.

speech@1 Start accepts wav for any model and voice and refuses every other
format with unsupported_feature, and a Start for the model deadline-probe
answers unavailable naming the caller's remaining time; Cancel ends any
operation; Observe is not
served (unsupported). endpoint@1 Describe names the program python-engine
0.1.0 and the one contract.
"""
import sys
from pathlib import Path

FLAT = Path(__file__).resolve().parents[5]
for module in ("abstraction-identity", "abstraction-inference", "abstraction-rights", "abstraction-job",
               "abstraction-provider-kit"):
    sys.path.insert(0, str(FLAT / module / "py"))

from abstraction.inference import api  # noqa: E402
from abstraction.ipc.receiver import ReceiverError, serve_provider  # noqa: E402
from abstraction.provider.engine import EngineManifest  # noqa: E402


class Speech(api.Speech):
    def start(self, request):
        if request.model == "deadline-probe":
            # The caller's remaining time as the dispatcher handed it to this
            # call (abstraction-ipc IPC-A1), in whole milliseconds.
            left = api.call_context().remaining()
            return api.Admission(outcome=api.StartOutcome.UNAVAILABLE,
                                 reason="remaining:%s" % ("none" if left is None else int(left * 1000)))
        if request.format != api.SpeechFormat.WAV:
            return api.Admission(outcome=api.StartOutcome.UNSUPPORTED_FEATURE, reason="format")
        return api.Admission(outcome=api.StartOutcome.ACCEPTED, operation="speech-1", host="python-engine",
                             model=request.model, retention_ms=60000, idle_ms=10000, retained_deltas=16)

    def observe(self, operation, cursor, max_deltas, max_bytes, wait_ms):
        raise api.ServiceError("unsupported", "observe is not served by the stand-in")

    def cancel(self, operation):
        return api.Cancellation(outcome=api.CancelOutcome.ENDED)


def main(argv):
    if len(argv) != 3 or argv[1] != "--endpoint":
        print("usage: engine.py --endpoint oa-endpoint:<N>", file=sys.stderr)
        return 2
    try:
        serve_provider([Speech()], EngineManifest(name="python-engine", version="0.1.0"), endpoint=argv[2],
                       log=lambda line: print(line, file=sys.stderr, flush=True))
    except ReceiverError as error:
        print(error, file=sys.stderr)
        return 3
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
