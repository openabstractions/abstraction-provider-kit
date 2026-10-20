# The Python receiving binding (stage E1)

Stage E1 of the 0.9.0 engine adoption design
gives Python engines OA's receiving side: `abstraction.ipc.receiver` in
abstraction-identity's Python tree, and OA's generated Python dispatchers
behind `serve_provider` (rulings 44.13 and 47, choices 15 and 16). The tests
here are its launcher. Each test creates a listening AF_UNIX socket in a new
folder, starts a Python stand-in with that one handle in its handle list as
`oa-endpoint:<N>`, closes its own copy, and calls the stand-in.

[`testdata/probe.py`](testdata/probe.py) is a `Receiver` with echo handlers.
[`testdata/engine.py`](testdata/engine.py) serves a handler of the generated
speech@1 class through `serve_provider`. `receiver_windows_test.go` holds the
cases:

- the launcher's single exchange, and a session with two sequential calls
  and a one-way frame on one connection;
- a stranger process of the same account refused with the IPC-P3 control
  `0xFFFFFFFE 0 0` on a single exchange and on a session opening, with no
  handler call;
- a stranger holding 140 idle connections, more than the 128 slots, leaves
  the launcher's call answered;
- an oversize header closed after its four bytes, before any body byte;
- an idle session ended with the closing marker `0xFFFFFFFF`;
- every endpoint argument other than `oa-endpoint:<N>` naming a listening
  AF_UNIX socket refused;
- `endpoint@1` `Describe`, and speech@1 Start, Observe and Cancel through OA's
  generated Go clients;
- no TCP or UDP socket in the stand-in's process.

```
py -3.12 scripts/gotest.py openabstractions-flat/abstraction-provider-kit/go/examples/pythonreceiver
```

The stand-ins run on the `python.exe` that `py -3.12` names; without it the
tests skip.

The receiver's Linux half (`SO_PEERCRED`) is run with python3 by
[`testdata/linux_receiver.py`](testdata/linux_receiver.py), from a copy of
`abstraction-identity/py` and this folder's `testdata` at the same relative
paths.
