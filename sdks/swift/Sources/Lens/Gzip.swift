import CLensZlib
import Foundation

func gzip(_ input: [UInt8]) -> Data? {
    var stream = z_stream()
    guard lens_deflate_init(&stream) == Z_OK else { return nil }
    defer { deflateEnd(&stream) }
    var output = [UInt8](repeating: 0, count: Int(deflateBound(&stream, uLong(input.count))))
    var source = input  // zlib asks for a mutable pointer, but does not write to it
    let status = source.withUnsafeMutableBufferPointer { from in
        output.withUnsafeMutableBufferPointer { to in
            stream.next_in = from.baseAddress
            stream.avail_in = uInt(from.count)
            stream.next_out = to.baseAddress
            stream.avail_out = uInt(to.count)
            return deflate(&stream, Z_FINISH)
        }
    }
    guard status == Z_STREAM_END else { return nil }
    return Data(output[..<Int(stream.total_out)])
}
