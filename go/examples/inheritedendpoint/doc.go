// Package inheritedendpoint is the stage E0 spike of
// designs/0.9.0/engine-adoption.md (ruling 47, choice 16): does a listening
// AF_UNIX socket a Go launcher creates and binds reach a C++ child through
// the handle list, and does the child read its launcher's process id as the
// kernel's peer id?
//
// The spike is endpoint_windows_test.go with testdata/child.cpp; README.md records
// its result.
package inheritedendpoint
