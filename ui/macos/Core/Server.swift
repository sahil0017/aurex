import Foundation

/// An `aurex-cli serve` started by the app. It stops when the app does, however the app
/// ends, because the app holds the other end of its standard input.
final class Server: @unchecked Sendable {
    private let process = Process()
    private let input = Pipe()

    static func isDatabase(_ dir: URL) -> Bool {
        FileManager.default.fileExists(atPath: dir.appendingPathComponent("data.aurex").path)
    }

    /// Connects to the database, starting a server unless one is already running.
    /// The server is nil if someone else's is used.
    static func open(_ dir: URL, cli: URL) async throws -> (Connection, Reply, Server?) {
        if let (c, hello) = try await Connection.open(dir) { return (c, hello, nil) }
        let s = Server()
        let errors = Pipe()
        s.process.executableURL = cli
        // Relative, because the path of a socket must be short.
        s.process.arguments = ["-db", ".", "-attached", "serve"]
        s.process.currentDirectoryURL = dir
        s.process.standardInput = s.input
        s.process.standardOutput = FileHandle.nullDevice
        s.process.standardError = errors
        do { try s.process.run() } catch {
            throw Failure(message: "The database engine could not be started: \(error.localizedDescription)")
        }
        // Opening can take a while after a crash, when changes are recovered.
        for _ in 0..<1200 {
            if !s.process.isRunning { break }
            if let (c, hello) = try await Connection.open(dir) { return (c, hello, s) }
            try await Task.sleep(nanoseconds: 50_000_000)
        }
        let stopped = !s.process.isRunning
        s.stop()
        guard stopped else { throw Failure(message: "The database engine did not answer within a minute.") }
        // It may have lost a race to serve the database with another program.
        if let (c, hello) = try await Connection.open(dir) { return (c, hello, nil) }
        let said = String(decoding: errors.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
        let reason = said.components(separatedBy: "error: ").last?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if reason.contains("temporarily unavailable") {
            throw Failure(message: "Another program has this database open. Close it there, or have it share the database by running it with “serve”, then try again.")
        }
        throw Failure(message: reason.isEmpty ? "The database could not be opened." : reason)
    }

    /// Tells the server to stop.
    func letGo() { try? input.fileHandleForWriting.close() }

    /// Stops the server and waits for it to finish.
    func stop() {
        letGo()
        if process.isRunning { process.waitUntilExit() }
    }
}
