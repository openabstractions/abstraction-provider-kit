// The engine side of the inherited-endpoint spike (engine-adoption.md stage
// E0; ruling 47, choice 16). It takes its endpoint as oa-endpoint:<N>, N the
// handle value of a listening AF_UNIX socket its launcher created, bound and
// passed in the handle list. It reads its parent's process id at start,
// accepts two connections, asks the kernel for each peer's process id with
// SIO_AF_UNIX_GETPEERPID, and writes one line to each peer:
//
//   family=<af> parent=<pid> peer=<pid> admit=<0|1> error=<wsa>
//
// admit is 1 when the peer is its parent. It opens no socket of its own.
//
// Build (x64 Native Tools environment):
//   cl /nologo /EHsc /W4 /Fe:child.exe child.cpp ws2_32.lib
#define WIN32_LEAN_AND_MEAN
#include <winsock2.h>
#include <afunix.h>
#include <windows.h>
#include <tlhelp32.h>

#include <cstdio>
#include <cstdlib>
#include <cwchar>

static DWORD parent_pid() {
    DWORD self = GetCurrentProcessId(), parent = 0;
    HANDLE snap = CreateToolhelp32Snapshot(TH32CS_SNAPPROCESS, 0);
    if (snap == INVALID_HANDLE_VALUE) return 0;
    PROCESSENTRY32W e{};
    e.dwSize = sizeof(e);
    for (BOOL ok = Process32FirstW(snap, &e); ok; ok = Process32NextW(snap, &e)) {
        if (e.th32ProcessID == self) {
            parent = e.th32ParentProcessID;
            break;
        }
    }
    CloseHandle(snap);
    return parent;
}

int wmain(int argc, wchar_t** argv) {
    const wchar_t prefix[] = L"oa-endpoint:";
    if (argc != 2 || wcsncmp(argv[1], prefix, wcslen(prefix)) != 0) {
        std::fprintf(stderr, "usage: child oa-endpoint:<N>\n");
        return 2;
    }
    SOCKET listener = static_cast<SOCKET>(_wcstoui64(argv[1] + wcslen(prefix), nullptr, 10));
    WSADATA wsa;
    if (int err = WSAStartup(MAKEWORD(2, 2), &wsa)) {
        std::fprintf(stderr, "WSAStartup %d\n", err);
        return 3;
    }
    DWORD parent = parent_pid();
    sockaddr_un local{};
    int length = sizeof(local);
    int family = getsockname(listener, reinterpret_cast<sockaddr*>(&local), &length) == 0 ? local.sun_family : -1;
    if (family != AF_UNIX) {
        std::fprintf(stderr, "the inherited handle is no AF_UNIX socket: family %d, error %d\n", family, WSAGetLastError());
        return 4;
    }
    for (int i = 0; i < 2; i++) {
        SOCKET c = accept(listener, nullptr, nullptr);
        if (c == INVALID_SOCKET) {
            std::fprintf(stderr, "accept on the inherited listener: error %d\n", WSAGetLastError());
            return 5;
        }
        ULONG peer = 0;
        DWORD returned = 0;
        int error = 0;
        if (WSAIoctl(c, SIO_AF_UNIX_GETPEERPID, nullptr, 0, &peer, sizeof(peer), &returned, nullptr, nullptr) != 0) {
            error = WSAGetLastError();
        }
        char line[160];
        int n = std::snprintf(line, sizeof(line), "family=%d parent=%lu peer=%lu admit=%d error=%d\n", family,
                              static_cast<unsigned long>(parent), static_cast<unsigned long>(peer),
                              error == 0 && peer != 0 && peer == parent ? 1 : 0, error);
        send(c, line, n, 0);
        shutdown(c, SD_BOTH);
        closesocket(c);
    }
    closesocket(listener);
    WSACleanup();
    return 0;
}
