// A C++ engine receiving a loan (loan_conformance_windows_test.go), the same
// lines as loan_c.c.
#define OA_MODEL_BYTES_IMPLEMENTATION
#include "oa_model_bytes.h"
#include "abstraction/storage/loan/rec.h"

#include <cstdio>
#include <cstdlib>

namespace loan = abstraction::storage::loan;

static void hex(const unsigned char* p, std::size_t n) {
    for (std::size_t i = 0; i < n; i++) std::printf("%02x", p[i]);
}

int main(int argc, char** argv) {
    if (argc != 2) return 2;
    try {
        loan::ReceivedLoan got = loan::receive_loan(std::strtoll(argv[1], nullptr, 10), *oa_handles_ops());
        for (const auto& p : got.document().parts) {
            auto r = got.mapped(p.role);
            if (!r) continue;
            const auto* data = static_cast<const unsigned char*>(r->data);
            std::uint64_t k = r->size < 16 ? r->size : 16;
            std::printf("part %s %llu ", p.role.c_str(), static_cast<unsigned long long>(r->size));
            hex(data, k);
            std::printf(" ");
            hex(data + r->size - k, k);
            std::printf("\n");
        }
        got.release();
        std::printf("released\n");
    } catch (const loan::ReceiveError& e) {
        std::printf("refused %s\n", e.word);
    } catch (const loan::Refusal& e) {
        std::printf("refused %s\n", e.word);
    }
    return 0;
}
