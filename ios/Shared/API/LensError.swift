import Foundation

/// Every failure the client reports. API errors carry the server's own message and hint.
enum LensError: Error, Sendable, Equatable, LocalizedError {
    case api(status: Int, code: String, message: String, hint: String?, position: Int?, retryAfter: Int?)
    case offline(String)
    case badResponse(String)
    case invalidServer(String)
    case signedOut

    var errorDescription: String? {
        switch self {
        case .api(_, _, let message, _, _, _): message
        case .offline(let s): s
        case .badResponse(let s): s
        case .invalidServer(let s): s
        case .signedOut: "You are signed out."
        }
    }

    var hint: String? {
        switch self {
        case .api(_, _, _, let hint, _, let retryAfter):
            if let retryAfter { return [hint, "Try again in \(retryAfter) s."].compactMap { $0 }.joined(separator: " ") }
            return hint
        case .offline: return "Check your connection and the server address."
        default: return nil
        }
    }

    var code: String? {
        if case .api(_, let code, _, _, _, _) = self { return code }
        return nil
    }

    var status: Int? {
        if case .api(let status, _, _, _, _, _) = self { return status }
        return nil
    }

    /// Byte offset into an LQL query for syntax errors.
    var position: Int? {
        if case .api(_, _, _, _, let position, _) = self { return position }
        return nil
    }

    var isUnauthorized: Bool { status == 401 || self == .signedOut }

    /// Message plus hint, for one text block.
    var fullText: String {
        [errorDescription, hint].compactMap { $0 }.joined(separator: "\n")
    }

    static func from(_ error: any Error) -> LensError {
        if let e = error as? LensError { return e }
        if let e = error as? URLError {
            switch e.code {
            case .notConnectedToInternet, .networkConnectionLost, .dataNotAllowed:
                return .offline("You are offline.")
            case .cannotFindHost, .cannotConnectToHost, .dnsLookupFailed:
                return .offline("Cannot reach the server.")
            case .timedOut:
                return .offline("The server took too long to answer.")
            case .serverCertificateUntrusted, .serverCertificateHasBadDate, .serverCertificateNotYetValid,
                 .serverCertificateHasUnknownRoot, .secureConnectionFailed:
                return .offline("The server's certificate is not valid.")
            case .appTransportSecurityRequiresSecureConnection:
                return .invalidServer("The server must use https.")
            default:
                return .offline(e.localizedDescription)
            }
        }
        if error is DecodingError {
            return .badResponse("The server sent an answer this app does not understand.")
        }
        return .badResponse(error.localizedDescription)
    }
}

struct APIErrorBody: Decodable {
    struct Inner: Decodable {
        let code: String
        let message: String
        let hint: String?
        let position: Int?
    }
    let error: Inner
}

extension Error {
    var lens: LensError { LensError.from(self) }
}
