// The Linux launcher of the receiver's cases: SO_PEERCRED admission on an
// inherited listener (ruling 47, choice 16). It creates, binds and listens on
// an AF_UNIX socket in a new folder, starts the probe (probe.cpp) with that
// descriptor as oa-endpoint:<N>, closes its own copy, and calls the probe as
// its launcher and from a forked stranger process.
//
//   g++ -std=c++17 -Wall -Wextra -pthread -I<identity>/cpp/include -I<identity>/cpp probe.cpp -o probe
//   g++ -std=c++17 -Wall -Wextra linux_receiver.cpp -o linux_receiver && ./linux_receiver ./probe
//
// Each case prints PASS or FAIL; the exit status is the number of failures.
#include <sys/socket.h>
#include <sys/un.h>
#include <sys/wait.h>
#include <fcntl.h>
#include <unistd.h>

#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <string>

static std::string path;
static int failures = 0;

static void check(bool ok, const char* name, const std::string& detail) {
    std::printf("%s %s %s\n", ok ? "PASS" : "FAIL", name, detail.c_str());
    if (!ok) ++failures;
}

static int dial() {
    int c = socket(AF_UNIX, SOCK_STREAM | SOCK_CLOEXEC, 0);
    sockaddr_un a{};
    a.sun_family = AF_UNIX;
    std::strncpy(a.sun_path, path.c_str(), sizeof a.sun_path - 1);
    if (connect(c, reinterpret_cast<sockaddr*>(&a), sizeof a) != 0) {
        close(c);
        return -1;
    }
    timeval t{10, 0};
    setsockopt(c, SOL_SOCKET, SO_RCVTIMEO, &t, sizeof t);
    return c;
}

static std::string word(uint32_t v) {
    return {static_cast<char>(v >> 24), static_cast<char>(v >> 16), static_cast<char>(v >> 8), static_cast<char>(v)};
}

static bool send_all(int c, const std::string& b) {
    return send(c, b.data(), b.size(), MSG_NOSIGNAL) == static_cast<ssize_t>(b.size());
}

static bool read_n(int c, std::string& out, size_t n) {
    out.assign(n, '\0');
    for (size_t got = 0; got < n;) {
        ssize_t r = recv(c, &out[got], n - got, 0);
        if (r <= 0) return false;
        got += static_cast<size_t>(r);
    }
    return true;
}

static uint32_t read_word(int c) {
    std::string b;
    if (!read_n(c, b, 4)) return 0xDEADBEEF;
    const auto* u = reinterpret_cast<const unsigned char*>(b.data());
    return (uint32_t(u[0]) << 24) | (uint32_t(u[1]) << 16) | (uint32_t(u[2]) << 8) | u[3];
}

// Everything the endpoint answers until it closes, in hexadecimal.
static std::string read_all_hex(int c) {
    std::string out;
    char b[64];
    for (ssize_t r; (r = recv(c, b, sizeof b, 0)) > 0;)
        for (ssize_t i = 0; i < r; ++i) {
            char h[3];
            std::snprintf(h, sizeof h, "%02x", static_cast<unsigned char>(b[i]));
            out += h;
        }
    return out;
}

static std::string exchange(const std::string& request) {
    int c = dial();
    if (c < 0) return "dial failed";
    std::string reply;
    if (!send_all(c, word(static_cast<uint32_t>(request.size())) + request)) reply = "send failed";
    else {
        uint32_t n = read_word(c);
        if (n > 1 << 20 || !read_n(c, reply, n)) reply = "read failed";
    }
    close(c);
    return reply;
}

int main(int argc, char** argv) {
    if (argc != 2) {
        std::fprintf(stderr, "usage: linux_receiver <probe>\n");
        return 2;
    }
    char dir[] = "/tmp/oaeXXXXXX";
    if (!mkdtemp(dir)) return 2;
    path = std::string(dir) + "/e.sock";
    int l = socket(AF_UNIX, SOCK_STREAM, 0);
    sockaddr_un a{};
    a.sun_family = AF_UNIX;
    std::strncpy(a.sun_path, path.c_str(), sizeof a.sun_path - 1);
    if (bind(l, reinterpret_cast<sockaddr*>(&a), sizeof a) != 0 || listen(l, 16) != 0) {
        std::perror("listen");
        return 2;
    }
    int out[2];
    if (pipe(out) != 0) return 2;
    pid_t engine = fork();
    if (engine == 0) {
        dup2(out[1], 1);
        close(out[0]);
        close(out[1]);
        std::string endpoint = "oa-endpoint:" + std::to_string(l);
        execl(argv[1], argv[1], endpoint.c_str(), "300", static_cast<char*>(nullptr));
        _exit(127);
    }
    close(out[1]);
    close(l);  // the launcher keeps no listener once the engine holds it

    char line[64] = {};
    ssize_t n = read(out[0], line, sizeof line - 1);
    std::string expected = "launcher " + std::to_string(getpid()) + "\n";
    check(n > 0 && expected == line, "launcher-pid", std::string(line, n > 0 ? static_cast<size_t>(n) : 0));

    check(exchange("hello") == "echo:hello", "single-exchange", "");

    int c = dial();
    bool session = c >= 0 && send_all(c, word(0x80000000u | 5)) && read_word(c) == 0x80000000u && send_all(c, "first");
    std::string body;
    uint32_t h = session ? read_word(c) : 0;
    session = session && (h & 0x80000000u) && read_n(c, body, h & 0x3FFFFFFF) && body == "echo:first";
    session = session && send_all(c, word(0x80000000u | 6) + "second");
    h = session ? read_word(c) : 0;
    session = session && (h & 0x80000000u) && read_n(c, body, h & 0x3FFFFFFF) && body == "echo:second";
    session = session && send_all(c, word(0xC0000000u | 3) + "one") && read_word(c) == 0x80000000u;
    check(session, "session", "");
    check(session && read_word(c) == 0xFFFFFFFFu, "idle-marker", "");
    if (c >= 0) close(c);

    int report[2];
    if (pipe(report) != 0) return 2;
    pid_t stranger = fork();
    if (stranger == 0) {
        close(report[0]);
        std::string seen;
        int s = dial();
        send_all(s, word(5) + "hello");
        seen = read_all_hex(s);
        close(s);
        s = dial();
        send_all(s, word(0x80000005u));
        seen += " " + read_all_hex(s);
        close(s);
        if (write(report[1], seen.data(), seen.size()) < 0) _exit(1);
        _exit(0);
    }
    close(report[1]);
    char seen[128] = {};
    n = read(report[0], seen, sizeof seen - 1);
    waitpid(stranger, nullptr, 0);
    check(std::string(seen, n > 0 ? static_cast<size_t>(n) : 0) == "fffffffe0000 fffffffe0000", "stranger-refused", seen);

    c = dial();
    send_all(c, word((1u << 20) + 1));
    check(c >= 0 && read_all_hex(c).empty(), "oversize-header", "");
    if (c >= 0) close(c);

    // More idle stranger connections than the 128 connection slots leave
    // the launcher served.
    int held[2], release[2];
    if (pipe(held) != 0 || pipe(release) != 0) return 2;
    pid_t holder = fork();
    if (holder == 0) {
        close(held[0]);
        close(release[1]);
        int opened = 0;
        for (int i = 0; i < 140; ++i)
            if (dial() >= 0) ++opened;
        if (write(held[1], &opened, sizeof opened) < 0) _exit(1);
        char b;
        while (read(release[0], &b, 1) > 0) {}
        _exit(0);
    }
    close(held[1]);
    close(release[0]);
    int opened = 0;
    n = read(held[0], &opened, sizeof opened);
    check(n == sizeof opened && opened == 140 && exchange("hello") == "echo:hello", "idle-strangers", std::to_string(opened));
    close(release[1]);
    waitpid(holder, nullptr, 0);

    check(exchange("count") == "5", "handler-calls", "");
    check(exchange("stop") == "stopping", "stop", "");
    int status = 0;
    waitpid(engine, &status, 0);
    check(WIFEXITED(status) && WEXITSTATUS(status) == 0, "exit", std::to_string(status));
    unlink(path.c_str());
    rmdir(dir);
    return failures;
}
