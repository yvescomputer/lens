#ifndef LENS_ZLIB_H
#define LENS_ZLIB_H

#include <zlib.h>

// zlib's own versions are macros, which Swift cannot see. 31 asks for a gzip header and trailer.
static inline int lens_deflate_init(z_stream *stream) {
    return deflateInit2(stream, Z_DEFAULT_COMPRESSION, Z_DEFLATED, 31, 8, Z_DEFAULT_STRATEGY);
}

static inline int lens_inflate_init(z_stream *stream) {
    return inflateInit2(stream, 31);
}

#endif
