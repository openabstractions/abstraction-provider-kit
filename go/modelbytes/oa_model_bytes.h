/* oa_model_bytes.h - the model bytes receiver, OpenAbstractions' reference
 * implementation (provider kit CONTRACT.md, "Model bytes", KIT-MB1..KIT-MB6).
 *
 * An engine OA launches receives a model's bytes as a model bytes URI in the
 * argument where it takes a model path today:
 *
 *     fd:<N>?offset=<bytes>&length=<bytes>[&sha256=<64 hex>][&lease=<M>][&kind=memory]
 *
 * N is a descriptor the engine holds: a HANDLE value on Windows, a file
 * descriptor elsewhere. lease names a pipe end whose closing tells OA the
 * engine holds no reference any more. kind=memory marks bytes OA filled into
 * memory and sealed. A string that does not start with "fd:" is a path.
 *
 * The receiver checks the descriptor's type, size and read-only state, and
 * for kind=memory its seal, maps offset..offset+length read-only and returns
 * the mapping. Every read through oa_model_bytes_read_at is bounds checked.
 *
 * Single file, no dependency beyond the platform's own headers. In exactly
 * one translation unit:
 *
 *     #define OA_MODEL_BYTES_IMPLEMENTATION
 *     #include "oa_model_bytes.h"
 *
 * Licence: MIT, as the engines that vendor it.
 */
/* The implementation needs POSIX.1-2008 (O_CLOEXEC, pread); a strict ISO C
 * build hides it unless a feature macro asks for it before the first system
 * header. */
#if defined(OA_MODEL_BYTES_IMPLEMENTATION) && !defined(_WIN32) && !defined(_POSIX_C_SOURCE) && \
    !defined(_GNU_SOURCE) && !defined(_DEFAULT_SOURCE) && !defined(_XOPEN_SOURCE)
#define _POSIX_C_SOURCE 200809L
#endif

#ifndef OA_MODEL_BYTES_H
#define OA_MODEL_BYTES_H

#include <stddef.h>
#include <stdint.h>

#ifdef __cplusplus
extern "C" {
#endif

enum {
    OA_MB_OK = 0,
    OA_MB_EURI = 1,      /* malformed URI, unknown or repeated parameter */
    OA_MB_EHANDLE = 2,   /* the descriptor is not one this process holds, or of the wrong type */
    OA_MB_EWRITABLE = 3, /* the descriptor allows writing, or a memory object is not sealed */
    OA_MB_ESIZE = 4,     /* offset + length lies beyond the object */
    OA_MB_EMAP = 5,      /* the read-only mapping failed */
    OA_MB_ERANGE = 6,    /* a read outside 0..length */
    OA_MB_EPATH = 7      /* a plain path could not be opened or mapped */
};

typedef struct oa_model_bytes {
    const void *data;   /* first byte of the object, read-only */
    uint64_t length;
    uint8_t sha256[32]; /* the digest OA proved, when has_sha256 */
    int has_sha256;
    int memory;         /* kind=memory */
    /* private */
    void *view_;
    uint64_t view_length_;
    intptr_t handle_;
    intptr_t lease_;
    int has_lease_;
} oa_model_bytes;

/* 1 when arg is a model bytes URI, 0 when it is a path. */
int oa_model_bytes_is_uri(const char *arg);
/* Open a URI or a path. On failure *out is zeroed and nothing stays open
 * except the lease, which is closed too. Returns OA_MB_OK or an OA_MB_E code. */
int oa_model_bytes_open(const char *arg, oa_model_bytes *out);
/* Copy n bytes at offset into dst. OA_MB_ERANGE unless offset + n <= length. */
int oa_model_bytes_read_at(const oa_model_bytes *mb, void *dst, size_t n, uint64_t offset);
/* Unmap, close the descriptor and end the lease. Safe to call twice. */
void oa_model_bytes_release(oa_model_bytes *mb);
/* A short English name of a code. */
const char *oa_model_bytes_error(int code);

/* The handle primitives of the shared language runtime (idl/LANGUAGE.md
 * DEF-A14; idl/EXCEPTIONS.md, class E2). A generated receiver takes them as
 * the oa_handle_ops table: oa_handles_ops() answers this file's. */
#ifndef OA_HANDLE_OPS_DEFINED
#define OA_HANDLE_OPS_DEFINED
// The handle primitives of the shared language runtime (idl/EXCEPTIONS.md,
// class E2). A primitive answers 0 or one of these codes.
#define OA_HANDLE_EHANDLE 1
#define OA_HANDLE_EWRITABLE 2
#define OA_HANDLE_ESIZE 3
#define OA_HANDLE_EMAP 4
#define OA_HANDLE_EDOCUMENT 5
typedef struct oa_handle_view { const void *data; uint64_t length; void *private_[2]; } oa_handle_view;
typedef struct oa_handle_ops {
    int (*read_document)(int64_t handle, size_t limit, unsigned char *buf, size_t *n);
    int (*no_inherit)(int64_t handle);
    int (*map_readonly)(int64_t handle, const char *kind, uint64_t offset, uint64_t length, oa_handle_view *out);
    void (*unmap)(oa_handle_view *view);
    void (*close)(int64_t handle);
} oa_handle_ops;
#endif

/* A handle value is canonical: on Windows its two low bits are clear (the
 * kernel ignores them, so h|1..h|3 alias h), elsewhere it fits an int. Every
 * primitive below treats any other value as naming no handle: no_inherit and
 * map_readonly refuse it with OA_HANDLE_EHANDLE, and close and read_document
 * close nothing for it. */
/* Read until the stream ends, at most limit bytes, into buf; close handle in
 * every case. OA_HANDLE_EDOCUMENT on an error or a longer stream. */
int oa_handles_read_document(int64_t handle, size_t limit, unsigned char *buf, size_t *n);
/* Keep handle from this process's children. */
int oa_handles_no_inherit(int64_t handle);
/* kind is "section" (Windows), "memfd" (Linux) or "file": check the object,
 * refuse a writable or raisable one and a range past its size, and map
 * offset..offset+length read-only. */
int oa_handles_map_readonly(int64_t handle, const char *kind, uint64_t offset, uint64_t length, oa_handle_view *out);
void oa_handles_unmap(oa_handle_view *view);
void oa_handles_close(int64_t handle);
/* This file's primitives as the table a generated receiver takes. */
const oa_handle_ops *oa_handles_ops(void);

#ifdef __cplusplus
}
#endif

#ifdef OA_MODEL_BYTES_IMPLEMENTATION

#include <string.h>

#ifdef _WIN32
#ifndef WIN32_LEAN_AND_MEAN
#define WIN32_LEAN_AND_MEAN
#endif
#include <windows.h>
#else
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <unistd.h>
#if defined(__linux__) && !defined(F_GET_SEALS)
/* linux/fcntl.h's memfd seal commands, hidden by a strict POSIX build. */
#define F_GET_SEALS 1034
#define F_SEAL_SHRINK 0x0002
#define F_SEAL_GROW 0x0004
#define F_SEAL_WRITE 0x0008
#endif
#endif

/* One read-only mapping: data is the first byte asked for, view and
 * view_length what was mapped from the allocation boundary below it. */
typedef struct oa_mb__view {
    const void *data;
    void *view;
    uint64_t view_length;
} oa_mb__view;

const char *oa_model_bytes_error(int code) {
    switch (code) {
    case OA_MB_OK: return "ok";
    case OA_MB_EURI: return "uri";
    case OA_MB_EHANDLE: return "handle";
    case OA_MB_EWRITABLE: return "writable";
    case OA_MB_ESIZE: return "size";
    case OA_MB_EMAP: return "map";
    case OA_MB_ERANGE: return "range";
    case OA_MB_EPATH: return "path";
    }
    return "unknown";
}

int oa_model_bytes_is_uri(const char *arg) {
    return arg != NULL && arg[0] == 'f' && arg[1] == 'd' && arg[2] == ':';
}

/* oa_mb__u64 parses decimal digits [s, e) with no sign and no leading zero
 * except "0" itself, refusing overflow. */
static int oa_mb__u64(const char *s, const char *e, uint64_t *v) {
    uint64_t x = 0;
    if (s >= e || e - s > 20 || (s[0] == '0' && e - s > 1)) return 0;
    for (; s < e; s++) {
        if (*s < '0' || *s > '9') return 0;
        if (x > (UINT64_MAX - (uint64_t)(*s - '0')) / 10) return 0;
        x = x * 10 + (uint64_t)(*s - '0');
    }
    *v = x;
    return 1;
}

static int oa_mb__hex(char c) {
    if (c >= '0' && c <= '9') return c - '0';
    if (c >= 'a' && c <= 'f') return c - 'a' + 10;
    return -1; /* upper case is refused: OA spells digests in lower case */
}

typedef struct oa_mb__uri {
    uint64_t fd, offset, length, lease;
    int has_offset, has_length, has_lease, has_sha, memory;
    uint8_t sha[32];
} oa_mb__uri;

static int oa_mb__parse(const char *arg, oa_mb__uri *u) {
    const char *p = arg + 3, *q, *end;
    int has_kind = 0;
    memset(u, 0, sizeof *u);
    q = strchr(p, '?');
    if (q == NULL || !oa_mb__u64(p, q, &u->fd)) return OA_MB_EURI;
    p = q + 1;
    end = p + strlen(p);
    while (p < end) {
        const char *amp = strchr(p, '&'), *eq;
        const char *stop = amp ? amp : end;
        size_t key;
        eq = (const char *)memchr(p, '=', (size_t)(stop - p));
        if (eq == NULL) return OA_MB_EURI;
        key = (size_t)(eq - p);
        eq++;
        if (key == 6 && memcmp(p, "offset", 6) == 0) {
            if (u->has_offset || !oa_mb__u64(eq, stop, &u->offset)) return OA_MB_EURI;
            u->has_offset = 1;
        } else if (key == 6 && memcmp(p, "length", 6) == 0) {
            if (u->has_length || !oa_mb__u64(eq, stop, &u->length)) return OA_MB_EURI;
            u->has_length = 1;
        } else if (key == 5 && memcmp(p, "lease", 5) == 0) {
            if (u->has_lease || !oa_mb__u64(eq, stop, &u->lease)) return OA_MB_EURI;
            u->has_lease = 1;
        } else if (key == 6 && memcmp(p, "sha256", 6) == 0) {
            int i;
            if (u->has_sha || stop - eq != 64) return OA_MB_EURI;
            for (i = 0; i < 32; i++) {
                int hi = oa_mb__hex(eq[2 * i]), lo = oa_mb__hex(eq[2 * i + 1]);
                if (hi < 0 || lo < 0) return OA_MB_EURI;
                u->sha[i] = (uint8_t)(hi << 4 | lo);
            }
            u->has_sha = 1;
        } else if (key == 4 && memcmp(p, "kind", 4) == 0) {
            if (has_kind || stop - eq != 6 || memcmp(eq, "memory", 6) != 0) return OA_MB_EURI;
            has_kind = 1;
            u->memory = 1;
        } else {
            return OA_MB_EURI;
        }
        p = amp ? amp + 1 : end;
        if (amp && p == end) return OA_MB_EURI; /* a trailing '&' */
    }
    if (!u->has_offset || !u->has_length || u->length == 0) return OA_MB_EURI;
    if (u->offset > UINT64_MAX - u->length) return OA_MB_EURI;
    return OA_MB_OK;
}

#ifdef _WIN32

/* ntdll's object and section queries, found at run time. */
typedef LONG(NTAPI *oa_mb__query_object)(HANDLE, int, PVOID, ULONG, PULONG);
typedef LONG(NTAPI *oa_mb__query_section)(HANDLE, int, PVOID, SIZE_T, PSIZE_T);

typedef struct {
    ULONG Attributes;
    ACCESS_MASK GrantedAccess;
    ULONG HandleCount, PointerCount, Reserved[10];
} oa_mb__basic;

typedef struct {
    USHORT Length, MaximumLength;
    PWSTR Buffer;
} oa_mb__unicode;

typedef struct {
    PVOID BaseAddress;
    ULONG AllocationAttributes;
    LARGE_INTEGER MaximumSize;
} oa_mb__section_basic;

#define OA_MB_SECTION_QUERY 0x0001
#define OA_MB_SECTION_MAP_WRITE 0x0002
#define OA_MB_SECTION_MAP_READ 0x0004
#define OA_MB_SECTION_MAP_EXECUTE 0x0008
#define OA_MB_SECTION_EXTEND_SIZE 0x0010
#define OA_MB_SEC_FILE 0x00800000

/* oa_mb__type reads the kernel object type of h: 1 a section, 2 a file, 0
 * anything else or no object at all. */
static int oa_mb__type(HANDLE h, ACCESS_MASK *granted) {
    HMODULE nt = GetModuleHandleW(L"ntdll.dll");
    oa_mb__query_object query = nt ? (oa_mb__query_object)(void (*)(void))GetProcAddress(nt, "NtQueryObject") : NULL;
    union { oa_mb__unicode name; BYTE raw[1024]; } type;
    oa_mb__basic basic;
    ULONG got = 0;
    if (query == NULL) return 0;
    if (query(h, 0 /* ObjectBasicInformation */, &basic, sizeof basic, &got) < 0) return 0;
    *granted = basic.GrantedAccess;
    if (query(h, 2 /* ObjectTypeInformation */, &type, sizeof type, &got) < 0) return 0;
    if (type.name.Length == 7 * sizeof(WCHAR) && memcmp(type.name.Buffer, L"Section", 7 * sizeof(WCHAR)) == 0) return 1;
    if (type.name.Length == 4 * sizeof(WCHAR) && memcmp(type.name.Buffer, L"File", 4 * sizeof(WCHAR)) == 0) return 2;
    return 0;
}

/* oa_mb__raisable reports whether any handle to h's object could be opened
 * for writing from this process: the seal OA's protected descriptor gives. */
static int oa_mb__raisable(HANDLE h, DWORD access) {
    HANDLE dup = NULL;
    if (!DuplicateHandle(GetCurrentProcess(), h, GetCurrentProcess(), &dup, access, FALSE, 0)) return 0;
    CloseHandle(dup);
    return 1;
}

/* oa_mb__map checks the object h names against memory (1: a sealed
 * pagefile-backed section; 0: a file handle or file-backed section), refuses a
 * writable or raisable one and a range past its size, and maps
 * offset..offset+length read-only. */
static int oa_mb__map(uint64_t fd, int memory, uint64_t offset, uint64_t length, oa_mb__view *out) {
    HANDLE h = (HANDLE)(uintptr_t)fd, mapping = NULL;
    ACCESS_MASK granted = 0;
    uint64_t size, start;
    SYSTEM_INFO si;
    void *view;
    int type = oa_mb__type(h, &granted);
    if (type == 0) return OA_MB_EHANDLE;
    /* The engine's own children never receive it. */
    SetHandleInformation(h, HANDLE_FLAG_INHERIT, 0);
    if (type == 1) {
        HMODULE nt = GetModuleHandleW(L"ntdll.dll");
        oa_mb__query_section query = (oa_mb__query_section)(void (*)(void))GetProcAddress(nt, "NtQuerySection");
        oa_mb__section_basic sb;
        SIZE_T got = 0;
        if (granted & (OA_MB_SECTION_MAP_WRITE | OA_MB_SECTION_MAP_EXECUTE | OA_MB_SECTION_EXTEND_SIZE | WRITE_DAC | WRITE_OWNER))
            return OA_MB_EWRITABLE;
        if (!(granted & OA_MB_SECTION_MAP_READ) || !(granted & OA_MB_SECTION_QUERY)) return OA_MB_EHANDLE;
        if (query == NULL || query(h, 0 /* SectionBasicInformation */, &sb, sizeof sb, &got) < 0) return OA_MB_EHANDLE;
        /* kind=memory is a pagefile-backed section; any other is file-backed. */
        if (memory == ((sb.AllocationAttributes & OA_MB_SEC_FILE) != 0)) return OA_MB_EHANDLE;
        if (oa_mb__raisable(h, OA_MB_SECTION_MAP_WRITE) || oa_mb__raisable(h, WRITE_DAC)) return OA_MB_EWRITABLE;
        size = (uint64_t)sb.MaximumSize.QuadPart;
    } else {
        LARGE_INTEGER fs;
        if (memory) return OA_MB_EHANDLE;
        if (granted & (FILE_WRITE_DATA | FILE_APPEND_DATA | WRITE_DAC | WRITE_OWNER | DELETE)) return OA_MB_EWRITABLE;
        if (!GetFileSizeEx(h, &fs)) return OA_MB_EHANDLE;
        size = (uint64_t)fs.QuadPart;
    }
    if (offset + length > size) return OA_MB_ESIZE;
    if (type == 2) {
        mapping = CreateFileMappingW(h, NULL, PAGE_READONLY, 0, 0, NULL);
        if (mapping == NULL) return OA_MB_EMAP;
    }
    GetSystemInfo(&si);
    start = offset - offset % si.dwAllocationGranularity;
    view = MapViewOfFile(mapping ? mapping : h, FILE_MAP_READ, (DWORD)(start >> 32), (DWORD)start,
                         (SIZE_T)(offset + length - start));
    if (mapping) CloseHandle(mapping);
    if (view == NULL) return OA_MB_EMAP;
    out->view = view;
    out->view_length = offset + length - start;
    out->data = (const uint8_t *)view + (offset - start);
    return OA_MB_OK;
}

static void oa_mb__unmap(void *view, uint64_t view_length) {
    (void)view_length;
    UnmapViewOfFile(view);
}

static void oa_mb__close(intptr_t h) {
    CloseHandle((HANDLE)h);
}

static int oa_mb__no_inherit(intptr_t h) {
    return SetHandleInformation((HANDLE)h, HANDLE_FLAG_INHERIT, 0) ? 0 : OA_MB_EHANDLE;
}

/* oa_mb__read reads up to n bytes of h into buf: the count, 0 at the
 * stream's end, -1 on an error. */
static long long oa_mb__read(intptr_t h, unsigned char *buf, size_t n) {
    DWORD got = 0;
    if (n > 0x40000000) n = 0x40000000;
    if (!ReadFile((HANDLE)h, buf, (DWORD)n, &got, NULL)) {
        return GetLastError() == ERROR_BROKEN_PIPE ? 0 : -1;
    }
    return (long long)got;
}

/* oa_mb__canonical reports whether h is a value this process can hold a
 * handle by. The kernel ignores a HANDLE value's two low bits, so h, h|1, h|2
 * and h|3 name one handle: only the value with both clear is taken, and a
 * document naming one handle by two values cannot have it closed twice. */
static int oa_mb__canonical(int64_t h) {
    return h >= 0 && (h & 3) == 0;
}

static int oa_mb__kind(const char *kind) {
    if (strcmp(kind, "section") == 0) return 1;
    if (strcmp(kind, "file") == 0) return 0;
    return -1; /* memfd names a Linux object */
}

static int oa_mb__open_path(const char *path, oa_model_bytes *mb) {
    int n = MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, path, -1, NULL, 0);
    WCHAR *w;
    HANDLE f, mapping;
    LARGE_INTEGER fs;
    void *view;
    if (n <= 0 || (w = (WCHAR *)HeapAlloc(GetProcessHeap(), 0, (SIZE_T)n * sizeof(WCHAR))) == NULL) return OA_MB_EPATH;
    MultiByteToWideChar(CP_UTF8, 0, path, -1, w, n);
    f = CreateFileW(w, GENERIC_READ, FILE_SHARE_READ, NULL, OPEN_EXISTING, FILE_ATTRIBUTE_NORMAL, NULL);
    HeapFree(GetProcessHeap(), 0, w);
    if (f == INVALID_HANDLE_VALUE) return OA_MB_EPATH;
    if (!GetFileSizeEx(f, &fs) || fs.QuadPart <= 0) { CloseHandle(f); return OA_MB_EPATH; }
    mapping = CreateFileMappingW(f, NULL, PAGE_READONLY, 0, 0, NULL);
    CloseHandle(f);
    if (mapping == NULL) return OA_MB_EPATH;
    view = MapViewOfFile(mapping, FILE_MAP_READ, 0, 0, 0);
    CloseHandle(mapping);
    if (view == NULL) return OA_MB_EPATH;
    mb->view_ = view;
    mb->view_length_ = (uint64_t)fs.QuadPart;
    mb->data = view;
    mb->length = (uint64_t)fs.QuadPart;
    mb->handle_ = 0;
    return OA_MB_OK;
}

static void oa_mb__close_lease(intptr_t lease) {
    CloseHandle((HANDLE)lease);
}

void oa_model_bytes_release(oa_model_bytes *mb) {
    if (mb == NULL) return;
    if (mb->view_) UnmapViewOfFile(mb->view_);
    if (mb->handle_) CloseHandle((HANDLE)mb->handle_);
    if (mb->has_lease_) oa_mb__close_lease(mb->lease_);
    memset(mb, 0, sizeof *mb);
}

#else /* POSIX */

static int oa_mb__map(uint64_t ufd, int memory, uint64_t offset, uint64_t length, oa_mb__view *out) {
    int fd = (int)ufd, flags;
    struct stat st;
    long page = sysconf(_SC_PAGESIZE);
    uint64_t start;
    void *view;
    if (ufd > 0x7fffffff || fstat(fd, &st) != 0) return OA_MB_EHANDLE;
    fcntl(fd, F_SETFD, FD_CLOEXEC);
    if (!S_ISREG(st.st_mode)) return OA_MB_EHANDLE;
    flags = fcntl(fd, F_GETFL);
    if (flags < 0) return OA_MB_EHANDLE;
    if ((flags & O_ACCMODE) != O_RDONLY) return OA_MB_EWRITABLE;
    if (memory) {
#if defined(__linux__) && defined(F_GET_SEALS)
        char link[64], target[16];
        ssize_t got;
        int seals = fcntl(fd, F_GET_SEALS);
        int need = F_SEAL_WRITE | F_SEAL_GROW | F_SEAL_SHRINK;
        /* A memory object is a memfd; a file of a file system is not. */
        snprintf(link, sizeof link, "/proc/self/fd/%d", fd);
        got = readlink(link, target, sizeof target);
        if (got < 7 || memcmp(target, "/memfd:", 7) != 0 || seals < 0) return OA_MB_EHANDLE;
        if ((seals & need) != need) return OA_MB_EWRITABLE;
#else
        return OA_MB_EHANDLE; /* no sealed memory object here */
#endif
    }
    if (offset + length > (uint64_t)st.st_size) return OA_MB_ESIZE;
    start = offset - offset % (uint64_t)page;
    view = mmap(NULL, (size_t)(offset + length - start), PROT_READ, MAP_SHARED, fd, (off_t)start);
    if (view == MAP_FAILED) return OA_MB_EMAP;
    out->view = view;
    out->view_length = offset + length - start;
    out->data = (const uint8_t *)view + (offset - start);
    return OA_MB_OK;
}

static void oa_mb__unmap(void *view, uint64_t view_length) {
    munmap(view, (size_t)view_length);
}

static void oa_mb__close(intptr_t h) {
    close((int)h);
}

static int oa_mb__no_inherit(intptr_t h) {
    if (h < 0 || h > 0x7fffffff) return OA_MB_EHANDLE;
    return fcntl((int)h, F_SETFD, FD_CLOEXEC) == 0 ? 0 : OA_MB_EHANDLE;
}

static long long oa_mb__read(intptr_t h, unsigned char *buf, size_t n) {
    ssize_t got;
    if (h < 0 || h > 0x7fffffff) return -1;
    do {
        got = read((int)h, buf, n);
    } while (got < 0 && errno == EINTR);
    return (long long)got;
}

/* oa_mb__canonical reports whether h is a descriptor value: the kernel
 * reads a descriptor as an int, so a larger value would name the descriptor
 * its low bits spell. */
static int oa_mb__canonical(int64_t h) {
    return h >= 0 && h <= 0x7fffffff;
}

static int oa_mb__kind(const char *kind) {
    if (strcmp(kind, "memfd") == 0) return 1;
    if (strcmp(kind, "file") == 0) return 0;
    return -1; /* section names a Windows object */
}

static int oa_mb__open_path(const char *path, oa_model_bytes *mb) {
    struct stat st;
    void *view;
    int fd = open(path, O_RDONLY | O_CLOEXEC);
    if (fd < 0) return OA_MB_EPATH;
    if (fstat(fd, &st) != 0 || !S_ISREG(st.st_mode) || st.st_size <= 0) { close(fd); return OA_MB_EPATH; }
    view = mmap(NULL, (size_t)st.st_size, PROT_READ, MAP_SHARED, fd, 0);
    close(fd);
    if (view == MAP_FAILED) return OA_MB_EPATH;
    mb->view_ = view;
    mb->view_length_ = (uint64_t)st.st_size;
    mb->data = view;
    mb->length = (uint64_t)st.st_size;
    mb->handle_ = -1;
    return OA_MB_OK;
}

static void oa_mb__close_lease(intptr_t lease) {
    close((int)lease);
}

void oa_model_bytes_release(oa_model_bytes *mb) {
    if (mb == NULL) return;
    if (mb->view_) munmap(mb->view_, (size_t)mb->view_length_);
    if (mb->handle_ > 0) close((int)mb->handle_);
    if (mb->has_lease_) oa_mb__close_lease(mb->lease_);
    memset(mb, 0, sizeof *mb);
}

#endif

static int oa_mb__open_handle(const oa_mb__uri *u, oa_model_bytes *mb) {
    oa_mb__view v;
    int rc = oa_mb__map(u->fd, u->memory, u->offset, u->length, &v);
    if (rc != OA_MB_OK) return rc;
    mb->view_ = v.view;
    mb->view_length_ = v.view_length;
    mb->data = v.data;
    mb->handle_ = (intptr_t)u->fd;
    return OA_MB_OK;
}

static int oa_handles__code(int rc) {
    switch (rc) {
    case OA_MB_OK: return 0;
    case OA_MB_EWRITABLE: return OA_HANDLE_EWRITABLE;
    case OA_MB_ESIZE: return OA_HANDLE_ESIZE;
    case OA_MB_EMAP: return OA_HANDLE_EMAP;
    }
    return OA_HANDLE_EHANDLE;
}

int oa_handles_read_document(int64_t handle, size_t limit, unsigned char *buf, size_t *n) {
    size_t total = 0;
    unsigned char extra;
    int rc = 0;
    if (n != NULL) *n = 0;
    if (!oa_mb__canonical(handle)) return OA_HANDLE_EDOCUMENT; /* names no handle to close */
    if (buf == NULL || n == NULL) {
        oa_mb__close((intptr_t)handle);
        return OA_HANDLE_EDOCUMENT;
    }
    for (;;) {
        long long got = total < limit ? oa_mb__read((intptr_t)handle, buf + total, limit - total)
                                      : oa_mb__read((intptr_t)handle, &extra, 1);
        if (got < 0 || (got > 0 && total >= limit)) {
            rc = OA_HANDLE_EDOCUMENT; /* an error, or a stream longer than limit */
            break;
        }
        if (got == 0) break;
        total += (size_t)got;
    }
    oa_mb__close((intptr_t)handle);
    *n = rc == 0 ? total : 0;
    return rc;
}

int oa_handles_no_inherit(int64_t handle) {
    return !oa_mb__canonical(handle) ? OA_HANDLE_EHANDLE : oa_handles__code(oa_mb__no_inherit((intptr_t)handle));
}

int oa_handles_map_readonly(int64_t handle, const char *kind, uint64_t offset, uint64_t length, oa_handle_view *out) {
    oa_mb__view v;
    int memory, rc;
    if (out == NULL) return OA_HANDLE_EMAP;
    memset(out, 0, sizeof *out);
    if (!oa_mb__canonical(handle) || kind == NULL || (memory = oa_mb__kind(kind)) < 0) return OA_HANDLE_EHANDLE;
    if (length == 0 || offset > UINT64_MAX - length) return OA_HANDLE_ESIZE;
    rc = oa_mb__map((uint64_t)handle, memory, offset, length, &v);
    if (rc != OA_MB_OK) return oa_handles__code(rc);
    out->data = v.data;
    out->length = length;
    out->private_[0] = v.view;
    out->private_[1] = (void *)(uintptr_t)v.view_length;
    return 0;
}

void oa_handles_unmap(oa_handle_view *view) {
    if (view == NULL || view->private_[0] == NULL) return;
    oa_mb__unmap(view->private_[0], (uint64_t)(uintptr_t)view->private_[1]);
    memset(view, 0, sizeof *view);
}

void oa_handles_close(int64_t handle) {
    if (oa_mb__canonical(handle)) oa_mb__close((intptr_t)handle);
}

const oa_handle_ops *oa_handles_ops(void) {
    static const oa_handle_ops ops = {oa_handles_read_document, oa_handles_no_inherit, oa_handles_map_readonly,
                                      oa_handles_unmap, oa_handles_close};
    return &ops;
}

int oa_model_bytes_open(const char *arg, oa_model_bytes *out) {
    oa_mb__uri u;
    int rc;
    if (out == NULL || arg == NULL) return OA_MB_EURI;
    memset(out, 0, sizeof *out);
    if (!oa_model_bytes_is_uri(arg)) return oa_mb__open_path(arg, out);
    rc = oa_mb__parse(arg, &u);
    if (rc != OA_MB_OK) return rc;
    if (u.has_lease) {
        /* The lease is the engine's from here: it ends with release, with a
         * refused open, or with the engine's exit. */
        out->lease_ = (intptr_t)u.lease;
        out->has_lease_ = 1;
#ifdef _WIN32
        SetHandleInformation((HANDLE)(uintptr_t)u.lease, HANDLE_FLAG_INHERIT, 0);
#else
        if (u.lease <= 0x7fffffff) fcntl((int)u.lease, F_SETFD, FD_CLOEXEC);
#endif
    }
    rc = oa_mb__open_handle(&u, out);
    if (rc != OA_MB_OK) {
        int had = out->has_lease_;
        intptr_t lease = out->lease_;
        memset(out, 0, sizeof *out);
        if (had) oa_mb__close_lease(lease);
        return rc;
    }
    out->length = u.length;
    out->memory = u.memory;
    out->has_sha256 = u.has_sha;
    memcpy(out->sha256, u.sha, sizeof u.sha);
    return OA_MB_OK;
}

int oa_model_bytes_read_at(const oa_model_bytes *mb, void *dst, size_t n, uint64_t offset) {
    if (mb == NULL || mb->data == NULL) return OA_MB_ERANGE;
    if (offset > mb->length || (uint64_t)n > mb->length - offset) return OA_MB_ERANGE;
    if (n) memcpy(dst, (const uint8_t *)mb->data + offset, n);
    return OA_MB_OK;
}

#endif /* OA_MODEL_BYTES_IMPLEMENTATION */
#endif /* OA_MODEL_BYTES_H */
