// A probe engine on abstraction/ipc/receiver.hpp for the receiver's tests. It
// takes its endpoint as its first argument, oa-endpoint:<N>, a session idle
// bound in milliseconds as an optional second one and a call budget in
// milliseconds as an optional third one; zero keeps a default. On Windows
// unavailable-proof injects one failed launcher recheck after accept. It writes
// "launcher <pid>" to stdout once the receiver holds the endpoint.
//
// Frames: "count" answers the number of handler calls before it, "stop"
// stops serving, and any other request frame is answered "echo:" followed by
// the frame. A one-way frame is counted. Every refusal and handler failure
// the receiver notes goes to stderr.
#include <atomic>
#include <cstdio>
#include <cstdlib>
#include <string>
#ifdef _WIN32
#ifndef NOMINMAX
#define NOMINMAX
#endif
#ifndef WIN32_LEAN_AND_MEAN
#define WIN32_LEAN_AND_MEAN
#endif
#include <winsock2.h>
#include <windows.h>
namespace {
DWORD accepting_thread;
bool unavailable_proof;
std::atomic<bool> fail_next_recheck{false};

DWORD probe_launcher_wait(HANDLE process, DWORD timeout) {
    if (::GetCurrentThreadId() != accepting_thread && fail_next_recheck.exchange(false)) return WAIT_OBJECT_0;
    return ::WaitForSingleObject(process, timeout);
}

int probe_recv(SOCKET socket, char* out, int size, int flags) {
    if (unavailable_proof && size == 13) std::fputs("probe: attempted request body read\n", stderr);
    return ::recv(socket, out, size, flags);
}
}
#define WaitForSingleObject probe_launcher_wait
#define recv probe_recv
#endif
#include <abstraction/ipc/receiver.hpp>
#ifdef _WIN32
#undef WaitForSingleObject
#undef recv
#endif

int main(int argc, char** argv) {
    bool extra_argument = argc > 4;
#ifdef _WIN32
    accepting_thread = ::GetCurrentThreadId();
    unavailable_proof = argc == 5 && std::string_view(argv[4]) == "unavailable-proof";
    fail_next_recheck = unavailable_proof;
    extra_argument = extra_argument && !unavailable_proof;
#endif
    if (argc < 2 || extra_argument) {
        std::fprintf(stderr, "usage: probe oa-endpoint:<N> [idle-ms [call-budget-ms [unavailable-proof]]]\n");
        return 2;
    }
    try {
        abstraction::ipc::ReceiverOptions options;
        options.log = [](const std::string& line) { std::fprintf(stderr, "%s\n", line.c_str()); };
        if (argc >= 3) options.idle = std::chrono::milliseconds(std::atoi(argv[2]));
        if (argc >= 4) options.call_budget = std::chrono::milliseconds(std::strtoll(argv[3], nullptr, 10));
#ifdef _WIN32
        if (unavailable_proof) options.max_sessions = 1;
#endif
        abstraction::ipc::Receiver receiver(argv[1], options);
        std::printf("launcher %llu\n", static_cast<unsigned long long>(receiver.launcher()));
        std::fflush(stdout);
        std::atomic<long> calls{0};
        abstraction::ipc::ReceiverHandlers handlers;
        handlers.exchange = [&](std::string_view frame) -> std::string {
            const long before = calls++;
            if (frame == "count") return std::to_string(before);
            if (frame == "stop") {
                receiver.stop();
                return "stopping";
            }
            return "echo:" + std::string(frame);
        };
        handlers.one_way = [&](std::string_view) { calls++; };
        receiver.serve(handlers);
    } catch (const std::exception& e) {
        std::fprintf(stderr, "%s\n", e.what());
        return 3;
    }
    return 0;
}
