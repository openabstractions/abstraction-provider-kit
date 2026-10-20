// Package enginereceiver tests the C++ receiving binding,
// abstraction/ipc/receiver.hpp, and the engine template's stand-in engine
// (designs/0.9.0/engine-adoption.md stage E1; ruling 47, choices 15 and 16).
//
// The tests are the launcher: they create a listening AF_UNIX socket, start
// the built engine with it as its one inherited handle, oa-endpoint:<N>, and
// call it as the launcher and as a stranger process of the same account.
// README.md says how to run them.
package enginereceiver
