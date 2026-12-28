import SwiftUI

/// One query editor. Each has a session of its own, so a transaction typed into one never
/// picks up, or is undone by, what the pages or other editors do.
@MainActor final class QueryTab: ObservableObject {
    enum Panel: String, CaseIterable { case data = "Results", messages = "Messages", plan = "Explain", history = "History" }
    struct Line: Identifiable { let id = UUID(); var text: String; var failed = false }

    let number: Int
    unowned let store: Store
    @Published var text: String
    /// The results that have rows, which are the ones worth a table.
    @Published private(set) var tables: [ResultSet] = []
    @Published var shown = 0
    @Published var error: String?
    @Published var messages: [Line] = []
    @Published var plan: ResultSet?
    @Published var panel = Panel.data
    @Published var time: Double?
    /// Where in the text the error is, in UTF-16 units.
    @Published var mark: Int?
    @Published var running = false
    @Published private(set) var inTransaction = false
    /// Whether others who want to write wait for it, as they do not after BEGIN CONCURRENT.
    @Published private(set) var blocking = false
    /// The saved query this is, or the file.
    @Published var name: String? { didSet { store.objectWillChange.send() } }
    @Published var file: URL? { didSet { store.objectWillChange.send() } }
    /// Its text as last saved there.
    @Published var stored: String?
    @Published private(set) var stopping = false
    private var connection: Connection?
    private var idle: Task<Void, Never>?
    private var ran = ""
    private var closed = false

    init(_ number: Int, store: Store, text: String) { (self.number, self.store, self.text) = (number, store, text) }

    /// Whether closing it would lose something.
    var unsaved: Bool { inTransaction || (stored.map { $0 != text } ?? (!text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && text != ran)) }
    var title: String { name ?? file?.lastPathComponent ?? "Query \(number)" }

    func stop() {
        guard running else { return }
        stopping = true
        connection?.stop()
    }

    func close() {
        closed = true
        idle?.cancel()
        if running { connection?.stop() }
        connection?.close()
    }

    /// Goes to where the pages are, unless a transaction holds it.
    func follow() async {
        guard !inTransaction, let connection else { return }
        _ = try? await connection.exec(store.position)
    }

    /// Runs statements, which are at a place in the text if it is given.
    func run(_ statements: String, explain: String? = nil, from: Int? = nil) async {
        let typed = statements.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !running, !closed, !typed.isEmpty else { return }
        idle?.cancel()
        (mark, error, running) = (nil, nil, true)
        store.remember(typed)
        defer { stopping = false }
        do {
            if connection == nil {
                guard let dir = store.directory, let (c, _) = try await Connection.open(dir) else {
                    throw Failure(message: "The database engine is no longer running.", lostConnection: true)
                }
                connection = c
                _ = try await c.exec(store.position)
            }
            guard let r = try await connection?.exec((explain ?? "") + typed), !closed else { return }
            time = r.milliseconds
            error = r.error
            // An added word moves the first line along.
            mark = r.error.flatMap { AQL.position(of: $0, in: (explain ?? "") + typed) }.flatMap { at in
                let start = from ?? (text as NSString).range(of: typed).location, within = at - (explain ?? "").utf16.count
                return start == NSNotFound || within < 0 ? nil : start + within
            }
            var said: [Line] = []
            for x in r.results {
                if !x.message.isEmpty { said.append(Line(text: x.message.capitalizedFirst)) }
                else if x.notices.isEmpty { said.append(Line(text: x.rows.isEmpty ? "Done" : "\(x.rows.count) rows")) }
                for n in x.notices { said.append(Line(text: "NOTICE:  " + n)) }
            }
            // A page of these is plenty to read, and thousands would be slow to show.
            if said.count > 1000 { said = [Line(text: "\(said.count - 1000) earlier messages are not shown.")] + said.suffix(1000) }
            if let e = r.error {
                said.append(Line(text: "ERROR:  " + e, failed: true))
                if stopping { said.append(Line(text: "The statement that was running changed nothing.")) }
            }
            said.append(Line(text: String(format: r.error == nil ? "Query returned successfully in %.1f ms." : "Stopped after %.1f ms.", r.milliseconds)))
            messages = said
            if explain != nil {
                plan = r.results.last
                panel = r.error == nil ? .plan : .messages
            } else {
                ran = text
                // Nobody looks through more than this, and thousands would be slow to list.
                tables = r.results.filter { !$0.columns.isEmpty }.suffix(100)
                shown = max(0, tables.count - 1)
                panel = r.error != nil || tables.isEmpty ? .messages : .data
            }
            running = false
            setTransaction(r)
            if r.inTransaction { watchForIdleness() } else { await store.follow(agent: r.agent, branch: r.branch) }
        } catch {
            guard !closed else { return }
            running = false
            store.lost(error.localizedDescription)
        }
    }

    private func setTransaction(_ r: Reply) {
        if r.inTransaction != inTransaction || r.blocking != blocking { store.objectWillChange.send() }
        (inTransaction, blocking) = (r.inTransaction, r.blocking)
    }

    /// How long the server lets the transaction be idle; see patience in server/local/local.go.
    var patience: (seconds: UInt64, text: String) { blocking ? (30, "30 seconds") : (600, "10 minutes") }

    /// The server rolls a transaction back after a time without activity. Asking it
    /// then keeps the page truthful, and clears the refusal it has waiting.
    private func watchForIdleness() {
        let (seconds, text) = patience
        idle = Task { [weak self] in
            try? await Task.sleep(nanoseconds: (seconds + 1) * 1_000_000_000)
            guard !Task.isCancelled, let self, !self.running, let r = try? await self.connection?.exec(""), !Task.isCancelled else { return }
            self.setTransaction(r)
            if !r.inTransaction {
                let why = "The transaction was rolled back after \(text) without activity."
                (self.error, self.panel) = (why, .messages)
                self.messages.append(Line(text: "ERROR:  " + why, failed: true))
                await self.store.refresh()
            }
        }
    }
}
