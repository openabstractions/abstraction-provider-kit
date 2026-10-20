/* A C engine waiting on a promised role (wait_part_windows_test.go): it
 * receives a lend2 loan, names each ready pipe it reads as "reading <N>",
 * then answers "wait <rc>" for wait_part("weights") and "released". */
#define OA_MODEL_BYTES_IMPLEMENTATION
#include "oa_model_bytes.h"
#define ABSTRACTION_RIGHTS_API_IMPLEMENTATION
#define ABSTRACTION_STORAGE_LEND2_IMPLEMENTATION
#include "abstraction/storage/lend2/rec.h"

#include <stdio.h>
#include <stdlib.h>

static const oa_handle_ops *real;

static int read_document(int64_t handle, size_t limit, unsigned char *buf, size_t *n) {
    if (limit == 1) {
        printf("reading %lld\n", (long long)handle);
        fflush(stdout);
    }
    return real->read_document(handle, limit, buf, n);
}

int main(int argc, char **argv) {
    oa_handle_ops ops;
    abstraction_storage_lend2_received_loan got;
    int rc;
    if (argc != 2) return 2;
    real = oa_handles_ops();
    ops = *real;
    ops.read_document = read_document;
    rc = abstraction_storage_lend2_receive_loan(strtoll(argv[1], NULL, 10), &ops, &got);
    if (rc != 0) {
        printf("refused %d\n", rc);
        return 0;
    }
    printf("wait %d\n", abstraction_storage_lend2_received_loan_wait_part(&got, "weights"));
    fflush(stdout);
    abstraction_storage_lend2_received_loan_release(&got);
    printf("released\n");
    return 0;
}
