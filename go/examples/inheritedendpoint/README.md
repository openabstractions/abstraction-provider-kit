# Inherited AF_UNIX endpoint (stage E0 spike)

Stage E0 of the 0.9.0 engine adoption design
asks whether ruling 47's engine endpoint works on Windows: a Go launcher
creates, binds and listens on an AF_UNIX socket, and a C++ child receives it
through the handle list as `oa-endpoint:<N>` and admits only its launcher by
the kernel's peer id.

`endpoint_windows_test.go` is the launcher. It creates the socket with
`WSA_FLAG_NO_HANDLE_INHERIT`, binds it to a path in a new temporary folder,
listens, marks that one handle inheritable, starts
[`testdata/child.cpp`](testdata/child.cpp) with it as the only additional
handle in the list, and closes its own copy. The launcher and then a
stranger process of the same account dial the path. The child accepts both
on the inherited listener, reads its parent's process id at start, and
answers each peer with the process id `SIO_AF_UNIX_GETPEERPID` names. No TCP
or UDP socket is opened.

```
OA_ENDPOINT_VCVARS="C:\Program Files\Microsoft Visual Studio\18\Community\VC\Auxiliary\Build\vcvars64.bat" \
  py -3.12 scripts/gotest.py openabstractions-flat/abstraction-provider-kit/go/examples/inheritedendpoint
```

`OA_ENDPOINT_CHILD` names a child already built; `OA_ENDPOINT_OUT` names a
file that receives the report. Without either variable the test skips.

## Result, 2026-11-25, Windows 11 Pro 26200, MSVC 14.51

Yes.

```
launcher pid 47444, child pid 59324, stranger pid 46196
child, launcher's connection: family=1 parent=47444 peer=47444 admit=1 error=0
child, stranger's connection: family=1 parent=47444 peer=46196 admit=0 error=0
launcher reads the server end's process id: 47444 (error <nil>)
```

- The inherited handle is a listening AF_UNIX socket in the child
  (`getsockname` answers family 1), and `accept` on it succeeds.
- The child reads its launcher's process id as the peer of the launcher's
  connection, and the stranger's own process id for the stranger. The
  engine's admission of 47.16 holds as ruled.
- From the launcher's side, `SIO_AF_UNIX_GETPEERPID` on the dialed socket
  names the launcher itself: the kernel records the process that bound and
  listened, and an inherited listener keeps that id after the launcher closes
  its copy. On an inherited endpoint, identity's `BindUnixServer` (ID-T8)
  binds the launcher, and the server end is the engine's because the
  launcher alone created the listener and handed its one handle to the
  engine's tree.
