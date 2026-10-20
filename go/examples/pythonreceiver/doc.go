// Package pythonreceiver tests the Python receiving binding,
// abstraction.ipc.receiver, and serve_provider with OA's generated Python
// dispatchers (designs/0.9.0/engine-adoption.md stage E1; rulings 44.13 and
// 47, choices 15 and 16).
//
// The tests are the launcher: they create a listening AF_UNIX socket, start a
// Python stand-in engine with it as its one inherited handle,
// oa-endpoint:<N>, and call it as the launcher and as a stranger process of
// the same account. README.md says how to run them.
package pythonreceiver
