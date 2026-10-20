# The C++ receiving binding and the engine template (stage E1)

Stage E1 of the 0.9.0 engine adoption design
gives C++ engines OA's receiving side: `abstraction/ipc/receiver.hpp` in
abstraction-identity's C++ tree (ruling 47, choices 15 and 16). The tests
here are its launcher. Each test creates a listening AF_UNIX socket in a new
folder, starts the engine with that one handle in its handle list as
`oa-endpoint:<N>`, closes its own copy, and calls the engine.

[`testdata/probe.cpp`](testdata/probe.cpp) is a receiver with echo handlers.
`receiver_windows_test.go` holds the receiver's cases:

- the launcher's single exchange, and a session with two sequential calls
  and a one-way frame on one connection;
- a stranger process of the same account refused with the IPC-P3 control
  `0xFFFFFFFE 0 0` on a single exchange and on a session opening, with no
  handler call;
- 140 idle connections from a stranger, more than the launcher's 128
  connection slots, with the launcher's call still answered at once;
- an oversize header closed after its four bytes, before any body byte;
- an idle session ended with the closing marker `0xFFFFFFFF`;
- every endpoint argument other than `oa-endpoint:<N>` naming a listening
  AF_UNIX socket refused;
- no TCP or UDP socket in the engine's process.

`template_windows_test.go` builds `adopters/engine-template` from the OpenAbstractions source
with its `build.bat`, packs it with `pack.py`, checks the packed files
against their pins, and starts the packed program with the manifest's
arguments. It calls `endpoint@1` `Describe`, chat@3 Start, Observe and
Cancel, and speech@1 Start, Observe and Cancel through OA's generated Go
clients.

```
OA_ENDPOINT_VCVARS="C:\Program Files\Microsoft Visual Studio\18\Community\VC\Auxiliary\Build\vcvars64.bat" \
  py -3.12 scripts/gotest.py openabstractions-flat/abstraction-provider-kit/go/examples/enginereceiver
```

`OA_ENDPOINT_CHILD` names a built probe and `OA_ENGINE_TEMPLATE` a built
`engine-template.exe`. Without them and without `OA_ENDPOINT_VCVARS` the
tests skip.

The receiver's Linux half (`SO_PEERCRED`) is compiled and run with g++ by
[`testdata/linux_receiver.cpp`](testdata/linux_receiver.cpp).
