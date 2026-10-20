/* A C engine receiving a loan (the loan conformance suite,
 * loan_conformance_windows_test.go): argv[1] is the oa-loan handle N. Prints
 * one "part <role> <length> <first 16 bytes> <last 16 bytes>" line per mapped
 * part in document order, then "released"; or "refused <word>". */
#define OA_MODEL_BYTES_IMPLEMENTATION
#include "oa_model_bytes.h"
#define ABSTRACTION_RIGHTS_API_IMPLEMENTATION
#define ABSTRACTION_STORAGE_LOAN_IMPLEMENTATION
#include "abstraction/storage/loan/rec.h"

#include <stdio.h>
#include <stdlib.h>

static void hex(const unsigned char *p, size_t n) {
    size_t i;
    for (i = 0; i < n; i++) printf("%02x", p[i]);
}

int main(int argc, char **argv) {
    abstraction_storage_loan_received_loan got;
    size_t i;
    int rc;
    if (argc != 2) return 2;
    rc = abstraction_storage_loan_receive_loan(strtoll(argv[1], NULL, 10), oa_handles_ops(), &got);
    if (rc != 0) {
        printf("refused %s\n", abstraction_storage_loan_word(rc));
        return 0;
    }
    for (i = 0; i < got.document->parts_count; i++) {
        const abstraction_storage_loan_part *p = &got.document->parts[i];
        const unsigned char *data;
        const void *v;
        uint64_t n, k;
        char role[160];
        memcpy(role, p->role.data, p->role.length);
        role[p->role.length] = 0;
        if (!abstraction_storage_loan_received_loan_mapped(&got, role, &v, &n)) continue;
        data = (const unsigned char *)v;
        k = n < 16 ? n : 16;
        printf("part %s %llu ", role, (unsigned long long)n);
        hex(data, (size_t)k);
        printf(" ");
        hex(data + n - k, (size_t)k);
        printf("\n");
    }
    abstraction_storage_loan_received_loan_release(&got);
    printf("released\n");
    return 0;
}
