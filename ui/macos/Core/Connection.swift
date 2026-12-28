import Foundation

struct Reply {
    var results: [ResultSet] = []
    var error: String?
    var agent = "", branch = ""
    var inTransaction = false
    /// Whether others who want to write wait for the transaction.
    var blocking = false
    var milliseconds = 0.0
}

/// A session on the server for a database, over the socket in its directory. Each
/// request and each reply is one line of JSON; see server/local/local.go.
final class Connection: @unchecked Sendable {
    private let fd: Int32
    private var pending = Data()
    private var broken = false
    private let queue = DispatchQueue(label: "aurex.connection")
    private let writing = NSLock()

    /// Nil if no server is listening.
    static func open(_ dir: URL, agent: String = "user") async throws -> (Connection, Reply)? {
        guard let fd = try dial(dir) else { return nil }
        let c = Connection(fd: fd)
        let hello = try await c.send(["Agent": agent, "Locked": false])
        if let e = hello.error { throw Failure(message: e) }
        return (c, hello)
    }

    private init(fd: Int32) { self.fd = fd }
    deinit { Darwin.close(fd) }

    /// Ends the session, even while a statement is running.
    func close() { shutdown(fd, SHUT_RDWR) }

    /// Stops what is being run, whose reply then says so. Does nothing otherwise.
    func stop() {
        DispatchQueue.global().async { try? self.write(Data("{\"Stop\":true}\n".utf8)) }
    }

    /// Runs statements. A statement's own failure is in the reply; losing the
    /// connection is thrown.
    func exec(_ aql: String, _ args: [Value] = []) async throws -> Reply {
        var request: [String: Any] = ["AQL": aql]
        if !args.isEmpty { request["Args"] = args.map(\.json) }
        return try await send(request)
    }

    private func send(_ message: [String: Any]) async throws -> Reply {
        let line = try JSONSerialization.data(withJSONObject: message) + Data([10])
        return try await withCheckedThrowingContinuation { done in
            queue.async { done.resume(with: Result { try self.roundTrip(line) }) }
        }
    }

    private func roundTrip(_ line: Data) throws -> Reply {
        let lost = Failure(message: "The connection to the database was lost. The last change may or may not have been saved.", lostConnection: true)
        if broken { throw lost }
        do {
            let start = DispatchTime.now().uptimeNanoseconds
            try write(line)
            let answer = try readLine()
            let end = DispatchTime.now().uptimeNanoseconds
            guard let o = try JSONSerialization.jsonObject(with: answer) as? [String: Any] else { throw lost }
            var r = Reply()
            r.milliseconds = Double(end - start) / 1e6
            r.results = (o["Results"] as? [[String: Any]] ?? []).map(ResultSet.init(json:))
            if let e = o["Error"] as? String, !e.isEmpty { r.error = e }
            r.agent = o["Agent"] as? String ?? ""
            r.branch = o["Branch"] as? String ?? ""
            r.inTransaction = o["InTransaction"] as? Bool ?? false
            r.blocking = o["Blocking"] as? Bool ?? r.inTransaction // an earlier server does not say
            return r
        } catch {
            broken = true
            throw lost
        }
    }

    private func write(_ data: Data) throws {
        writing.lock()
        defer { writing.unlock() }
        try data.withUnsafeBytes { (p: UnsafeRawBufferPointer) in
            var at = 0
            while at < p.count {
                let n = Darwin.write(fd, p.baseAddress! + at, p.count - at)
                if n < 0 && errno == EINTR { continue }
                if n <= 0 { throw POSIXError(.EPIPE) }
                at += n
            }
        }
    }

    private func readLine() throws -> Data {
        var searched = 0
        var chunk = [UInt8](repeating: 0, count: 1 << 16)
        while true {
            if let end = pending[(pending.startIndex + searched)...].firstIndex(of: 10) {
                let line = Data(pending[..<end])
                pending = Data(pending[(end + 1)...])
                return line
            }
            searched = pending.count
            let n = read(fd, &chunk, chunk.count)
            if n < 0 && errno == EINTR { continue }
            if n <= 0 { throw POSIXError(.ECONNRESET) }
            pending.append(contentsOf: chunk[0..<n])
        }
    }

    private static let directory = NSLock()

    private static func dial(_ dir: URL) throws -> Int32? {
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { throw Failure(message: "Could not open a socket: \(String(cString: strerror(errno)))") }
        var on: Int32 = 1
        setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &on, socklen_t(MemoryLayout<Int32>.size))
        var address = sockaddr_un()
        address.sun_family = sa_family_t(AF_UNIX)
        let room = MemoryLayout.size(ofValue: address.sun_path)
        var path = dir.appendingPathComponent("aurex.sock").path

        // Socket paths are limited to about 100 bytes, so reach a longer one from
        // inside its directory. Everything else in the app uses absolute paths.
        directory.lock()
        defer { directory.unlock() }
        var back: String?
        if path.utf8.count >= room {
            back = FileManager.default.currentDirectoryPath
            guard FileManager.default.changeCurrentDirectoryPath(dir.path) else { Darwin.close(fd); return nil }
            path = "aurex.sock"
        }
        defer { if let back { _ = FileManager.default.changeCurrentDirectoryPath(back) } }

        withUnsafeMutableBytes(of: &address.sun_path) { p in
            for (i, b) in path.utf8.enumerated() { p[i] = b }
        }
        let status = withUnsafePointer(to: &address) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        if status == 0 { return fd }
        let problem = errno
        Darwin.close(fd)
        if problem == EACCES || problem == EPERM {
            throw Failure(message: "You do not have permission to use this database.")
        }
        return nil // no socket, or one left by a server that was killed
    }
}
