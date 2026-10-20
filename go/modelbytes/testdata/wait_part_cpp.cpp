// A C++ engine waiting on a promised role (wait_part_windows_test.go), the
// same lines as wait_part_c.c.
#define OA_MODEL_BYTES_IMPLEMENTATION
#include "oa_model_bytes.h"
#include "abstraction/storage/lend2/rec.h"

#include <cstdio>
#include <cstdlib>

namespace lend2 = abstraction::storage::lend2;

static const oa_handle_ops* real;

static int read_document(std::int64_t handle, std::size_t limit, unsigned char* buf, std::size_t* n) {
    if (limit == 1) {
        std::printf("reading %lld\n", static_cast<long long>(handle));
        std::fflush(stdout);
    }
    return real->read_document(handle, limit, buf, n);
}

int main(int argc, char** argv) {
    if (argc != 2) return 2;
    real = oa_handles_ops();
    static oa_handle_ops ops = *real;
    ops.read_document = read_document;
    try {
        lend2::ReceivedLoan got = lend2::receive_loan(std::strtoll(argv[1], nullptr, 10), ops);
        int rc = 0;
        try {
            rc = got.wait_part("weights") ? 1 : 0;
        } catch (const lend2::ReceiveError&) {
            rc = -1;
        }
        std::printf("wait %d\n", rc);
        std::fflush(stdout);
        got.release();
        std::printf("released\n");
    } catch (const lend2::ReceiveError& e) {
        std::printf("refused %s\n", e.word);
    } catch (const lend2::Refusal& e) {
        std::printf("refused %s\n", e.word);
    }
    return 0;
}
