/*
 * test_mskblob.c — checks mskblob_open_reader against mskblob_open.
 *
 *   cc -std=c99 -Wall -Wextra -pedantic -o test_mskblob test_mskblob.c mskblob.c
 *   test_mskblob <file.blob>
 *
 * Opens the blob twice — mapped, and through a read function over the same
 * file — and checks that both give the same header, the same entries and the
 * same bytes by every way of reading them, nested blobs included; that
 * opening costs two reads and none of the data; that a range costs only its
 * bytes; and that a reader that fails, or a size that lies, is reported
 * rather than believed. Any blob will do; one with nested blobs, a mime and
 * a date exercises more. Exit code 0 when all good.
 */
#ifdef _MSC_VER
#define _CRT_SECURE_NO_WARNINGS
#endif
#if !defined(_WIN32) && !defined(_FILE_OFFSET_BITS)
#define _FILE_OFFSET_BITS 64
#endif
#if !defined(_WIN32) && !defined(_POSIX_C_SOURCE)
#define _POSIX_C_SOURCE 200809L /* fseeko */
#endif

#include "mskblob.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

static int bad = 0;

static void check(int ok, const char *what, const char *name)
{
    if (!ok) {
        printf("BAD   %s%s%s\n", what, name ? ": " : "", name ? name : "");
        bad++;
    }
}

/* The origin: a file read with seek + read, counting what is asked of it. */
typedef struct {
    FILE    *f;
    unsigned calls;
    uint64_t bytes;
    int      fail; /* when set, every read fails with this code */
} origin;

static int origin_read(void *ctx, uint64_t off, void *buf, size_t len)
{
    origin *o = (origin *)ctx;
    o->calls++;
    if (o->fail)
        return o->fail;
#ifdef _WIN32
    if (_fseeki64(o->f, (__int64)off, SEEK_SET) != 0)
        return MSKBLOB_E_IO;
#else
    if (fseeko(o->f, (off_t)off, SEEK_SET) != 0)
        return MSKBLOB_E_IO;
#endif
    if (fread(buf, 1, len, o->f) != len)
        return MSKBLOB_E_IO;
    o->bytes += len;
    return MSKBLOB_OK;
}

static uint64_t file_size(FILE *f)
{
    uint64_t n;
#ifdef _WIN32
    _fseeki64(f, 0, SEEK_END);
    n = (uint64_t)_ftelli64(f);
#else
    fseeko(f, 0, SEEK_END);
    n = (uint64_t)ftello(f);
#endif
    rewind(f);
    return n;
}

static const char *name_of(const mskblob_item *it)
{
    return it->url[0] ? it->url : it->key;
}

/* compare checks that r (through the reader) is the blob m (mapped) is, and
 * descends into the nested blobs. o counts what r asked of the origin. */
static void compare(mskblob *m, mskblob *r, origin *o, int depth)
{
    const mskblob_header *hm = mskblob_hdr(m), *hr = mskblob_hdr(r);
    uint32_t i;

    check(hm->version == hr->version && hm->nocase == hr->nocase && hm->count == hr->count
          && hm->data_crc32 == hr->data_crc32 && hm->data_offset == hr->data_offset
          && hm->data_size == hr->data_size && hm->time == hr->time && strcmp(hm->id, hr->id) == 0,
          "header differs", hm->id);
    check(mskblob_verify_all(r) == MSKBLOB_OK, "verify_all through the reader", hm->id);
    if (hm->count != hr->count)
        return;

    for (i = 0; i < hm->count; i++) {
        const mskblob_item *a = mskblob_at(m, i), *b = mskblob_at(r, i);
        const uint8_t *bytes = (const uint8_t *)mskblob_data(m, a);
        const char *name = name_of(a);
        void *all = NULL;
        size_t len = 0, got = 0, total = 0;
        uint8_t chunk[1000];
        uint64_t before;

        check(strcmp(a->key, b->key) == 0 && strcmp(a->url, b->url) == 0 && strcmp(a->filename, b->filename) == 0
              && strcmp(a->mime, b->mime) == 0 && a->size == b->size && a->offset == b->offset
              && a->crc32 == b->crc32 && a->restype == b->restype, "entry differs", name);
        check(mskblob_data(r, b) == NULL, "mskblob_data gave a pointer without bytes in memory", name);
        check(mskblob_find_url(r, a->url) == (a->url[0] ? b : NULL) || a->url[0] == 0, "find_url", name);
        check(mskblob_verify(r, b) == MSKBLOB_OK, "verify", name);

        /* Whole. */
        check(mskblob_readall(r, b, &all, &len) == MSKBLOB_OK && len == (size_t)a->size
              && (len == 0 || memcmp(all, bytes, len) == 0) && ((const char *)all)[len] == 0,
              "readall", name);
        free(all);

        /* In chunks, the ReadFile way. */
        mskblob_readseek(r, b, 0);
        for (;;) {
            if (mskblob_readbytes(r, b, chunk, sizeof chunk, &got) != MSKBLOB_OK) {
                check(0, "readbytes failed", name);
                break;
            }
            if (!got)
                break;
            if (memcmp(chunk, bytes + total, got) != 0) {
                check(0, "readbytes gave other bytes", name);
                break;
            }
            total += got;
        }
        check(total == (size_t)a->size, "readbytes did not reach the end", name);

        /* A part from the middle costs its bytes and nothing else. */
        if (a->size >= 8) {
            uint64_t at = a->size / 2;
            before = o->bytes;
            got = mskblob_read(r, b, at, chunk, 5);
            check(got == 5 && memcmp(chunk, bytes + at, 5) == 0, "read from the middle", name);
            check(o->bytes - before == 5, "a 5-byte read took more than 5 bytes from the origin", name);
        }
        /* The tail, clipped; and past the end. */
        got = mskblob_read(r, b, a->size > 3 ? a->size - 3 : 0, chunk, sizeof chunk);
        check(got == (a->size > 3 ? 3 : (size_t)a->size), "read at the tail is not clipped", name);
        check(mskblob_read(r, b, a->size, chunk, sizeof chunk) == 0, "read past the end", name);

        /* Nested: in place on both sides, through the same origin. */
        if ((a->restype & MSKBLOB_MSKBLOB) && depth < 8) {
            mskblob *cm = NULL, *cr = NULL;
            int em = mskblob_open_nested(m, a, &cm), er = mskblob_open_nested(r, b, &cr);
            check(em == er, "open_nested disagrees", name);
            if (em == MSKBLOB_OK && er == MSKBLOB_OK)
                compare(cm, cr, o, depth + 1);
            mskblob_close(cr);
            mskblob_close(cm);
        } else {
            mskblob *c = NULL;
            check(mskblob_open_nested(r, b, &c) == MSKBLOB_E_NOT_A_BLOB || (a->restype & MSKBLOB_MSKBLOB),
                  "open_nested on a plain entry", name);
            mskblob_close(c);
        }
    }
}

/* extract_check extracts the first non-empty entry through the reader and
 * reads the file back. */
static void extract_check(mskblob *m, mskblob *r, const char *out)
{
    uint32_t i;
    for (i = 0; i < mskblob_count(m); i++) {
        const mskblob_item *a = mskblob_at(m, i), *b = mskblob_at(r, i);
        mskblob_item wrong;
        FILE *f;
        uint8_t *back;
        if (!a->size)
            continue;
        check(mskblob_extract(r, b, out) == MSKBLOB_OK, "extract", name_of(a));
        f = fopen(out, "rb");
        back = (uint8_t *)malloc((size_t)a->size + 1);
        check(f && back && fread(back, 1, (size_t)a->size + 1, f) == (size_t)a->size
              && memcmp(back, mskblob_data(m, a), (size_t)a->size) == 0, "extracted file differs", name_of(a));
        free(back);
        if (f)
            fclose(f);
        /* An entry that does not check out leaves no file behind. */
        wrong = *b;
        wrong.crc32 ^= 1;
        check(mskblob_extract(r, &wrong, out) == MSKBLOB_E_CRC, "extract with a wrong crc", name_of(a));
        f = fopen(out, "rb");
        check(f == NULL, "a failed extract left its file", name_of(a));
        if (f) {
            fclose(f);
            remove(out);
        }
        check(mskblob_verify(r, &wrong) == MSKBLOB_E_CRC, "verify with a wrong crc", name_of(a));
        return;
    }
}

int main(int argc, char **argv)
{
    mskblob *m = NULL, *r = NULL, *x = NULL;
    origin o;
    uint64_t size;
    char out[1024];
    int err;

    if (argc < 2) {
        fprintf(stderr, "usage: test_mskblob <file.blob>\n");
        return 2;
    }
    memset(&o, 0, sizeof o);
    if ((err = mskblob_open(argv[1], &m)) != MSKBLOB_OK || !(o.f = fopen(argv[1], "rb"))) {
        fprintf(stderr, "test_mskblob: cannot open %s: %s\n", argv[1], mskblob_strerror(err));
        return 2;
    }
    size = file_size(o.f);

    err = mskblob_open_reader(origin_read, &o, size, &r);
    check(err == MSKBLOB_OK, "open_reader", mskblob_strerror(err));
    if (err != MSKBLOB_OK)
        return 1;
    check(o.calls == 2, "opening did not take exactly two reads (header, index)", NULL);
    check(o.bytes == mskblob_hdr(r)->data_offset, "opening read something of the data", NULL);

    compare(m, r, &o, 0);

    if (strlen(argv[1]) < sizeof out - 16) {
        sprintf(out, "%s.extract.tmp", argv[1]);
        extract_check(m, r, out);
    }

    /* A reader that fails says so through every call that needs bytes. */
    if (mskblob_count(r)) {
        const mskblob_item *it = mskblob_at(r, 0);
        uint8_t buf[16];
        size_t got = 99;
        void *all = (void *)buf;
        o.fail = MSKBLOB_E_IO;
        if (it->size) {
            check(mskblob_readseek(r, it, 0) == MSKBLOB_OK && mskblob_readbytes(r, it, buf, sizeof buf, &got) == MSKBLOB_E_IO && got == 0,
                  "readbytes over a failing reader", NULL);
            check(mskblob_read(r, it, 0, buf, sizeof buf) == 0, "read over a failing reader", NULL);
            check(mskblob_readall(r, it, &all, NULL) == MSKBLOB_E_IO && all == NULL, "readall over a failing reader", NULL);
            check(mskblob_verify(r, it) == MSKBLOB_E_IO, "verify over a failing reader", NULL);
        }
        o.fail = 7; /* not one of ours: reported as an I/O error */
        if (mskblob_hdr(r)->data_size)
            check(mskblob_verify_all(r) == MSKBLOB_E_IO, "a reader's own error code is not mapped", NULL);
        o.fail = 0;
        if (it->size) /* and it recovers: the position did not move */
            check(mskblob_readbytes(r, it, buf, 1, &got) == MSKBLOB_OK && got == 1, "readbytes after the reader recovered", NULL);
    }
    o.fail = MSKBLOB_E_IO;
    check(mskblob_open_reader(origin_read, &o, size, &x) == MSKBLOB_E_IO && x == NULL, "open over a failing reader", NULL);
    o.fail = 0;

    /* Sizes that lie, and arguments that are not there. */
    check(mskblob_open_reader(origin_read, &o, MSKBLOB_META - 1, &x) == MSKBLOB_E_TRUNCATED, "a size shorter than the header", NULL);
    if (mskblob_hdr(r)->data_offset > MSKBLOB_META)
        check(mskblob_open_reader(origin_read, &o, MSKBLOB_META, &x) == MSKBLOB_E_TRUNCATED, "a size that stops at the header", NULL);
    if (mskblob_hdr(r)->data_size)
        check(mskblob_open_reader(origin_read, &o, size - 1, &x) == MSKBLOB_E_TRUNCATED, "a size one byte short", NULL);
    check(mskblob_open_reader(NULL, &o, size, &x) == MSKBLOB_E_ARGUMENT, "a NULL reader", NULL);
    check(mskblob_open_reader(origin_read, &o, size, NULL) == MSKBLOB_E_ARGUMENT, "a NULL out", NULL);

    printf("%s  %u entries through a reader, %u reads, %llu of %llu bytes fetched: %d bad\n",
           mskblob_hdr(r)->id, (unsigned)mskblob_count(r), o.calls,
           (unsigned long long)o.bytes, (unsigned long long)size, bad);

    mskblob_close(r);
    mskblob_close(m);
    fclose(o.f);
    return bad ? 1 : 0;
}
