import SwiftUI

enum Page: Hashable {
    case overview, review, claims, decisions, relations, branches, tasks, health
    case collection(String)
    case view(String)
    case query(Int)
}

/// The open database, and what every page shares.
@MainActor final class Store: ObservableObject {
    enum Phase: Equatable { case closed, opening(String), open, lost(String) }

    @Published var phase = Phase.closed
    @Published var page: Page? = .overview {
        didSet {
            if page != oldValue { (claim, trail) = (nil, []) }
            if page != .claims && page != .decisions { asOf = nil }
            if let page, !tabs.contains(page) { addTab(page) }
        }
    }
    @Published private(set) var tabs: [Page] = [.overview]
    /// A tab opened by looking around, which the next one replaces. Double-clicking it,
    /// or editing in it, keeps it.
    @Published private(set) var preview: Page?
    /// The claim being looked at, and those it was reached through.
    @Published private(set) var claim: String?
    @Published private(set) var trail: [String] = []
    /// The entity at the centre of the relations page.
    @Published var centre: String?
    @Published var form: Form?
    @Published var searching = false
    /// The moment to show claims as of. Nil is now.
    @Published var asOf: Date?
    /// What needs someone to look at it, on this branch.
    @Published private(set) var stale: [Claim] = []
    @Published private(set) var disputed: [Claim] = []
    @Published private(set) var directory: URL?
    @Published private(set) var agent = "user"
    @Published private(set) var branch = "main"
    @Published private(set) var branches: [Branch] = []
    @Published private(set) var agents: [Agent] = []
    @Published private(set) var collections: [Collection] = []
    @Published private(set) var views: [Shown] = []
    /// How many rows each table has, once counted.
    @Published private(set) var counts: [String: Int] = [:]
    /// Rises whenever the data may have changed. Pages reload when it does.
    @Published private(set) var revision = 0
    @Published var problem: String?
    @Published var toast: Toast?
    @Published private(set) var recent: [URL] = []

    /// Which records each collection shows.
    @Published var looks: [String: Look] = [:]
    /// Where references were followed from, to go back to.
    @Published private(set) var cameFrom: [Place] = []
    struct Place { var name: String, look: Look, to: String }
    /// Of columns the user resized, by collection and field.
    var widths: [String: [String: Double]] = [:]
    @Published private(set) var saved: [SavedQuery] = []
    /// Whether the panel with the whole of a value is open.
    @Published var viewingValue = UserDefaults.standard.bool(forKey: "viewingValue") {
        didSet { UserDefaults.standard.set(viewingValue, forKey: "viewingValue") }
    }
    /// Whether a page has been waiting long enough to say so.
    @Published private(set) var slow = false
    private var waiting = 0
    private var slowness: Task<Void, Never>?

    /// Tabs with edits that are not saved.
    @Published var drafts: Set<Page> = []
    private(set) var queries: [Int: QueryTab] = [:]
    private var lastQuery = 0
    @Published private(set) var history: [String] = []

    /// Forms that can be opened from anywhere.
    enum Form: String, Identifiable, CaseIterable {
        case claim = "New Claim", decision = "Record Decision", branch = "New Branch", collection = "New Table"
        case task = "Assign Task", agent = "Add Agent", connect = "Connect Two Things"
        var id: String { rawValue }
    }

    struct Toast: Identifiable, Equatable {
        let id = UUID()
        var text: String
        var notes: [String]
    }

    /// How long the last statements for a page took, in milliseconds.
    private(set) var lastTime = 0.0
    private var pages: Connection?
    /// For what takes long to work out, so that the pages do not wait for it.
    private var background: Connection?
    /// How long the last reload took, in seconds, and when it ended.
    private var cost = 0.0, reloaded = Date.distantPast
    /// A server that is stopping, which has the database until then.
    private var stopping: Task<Void, Never>?
    private var server: Server?
    private var watcher: Task<Void, Never>?
    private var seen: [String] = []

    var name: String { directory?.deletingPathExtension().lastPathComponent ?? "AUREX" }
    var sharesServer: Bool { server == nil }
    var canWrite: Bool { branches.first { $0.name == branch }?.isOpen ?? true }
    var openBranches: [Branch] { branches.filter(\.isOpen) }

    init() {
        recent = (UserDefaults.standard.stringArray(forKey: "recent") ?? []).map { URL(fileURLWithPath: $0) }.filter(Server.isDatabase)
        history = UserDefaults.standard.stringArray(forKey: "history") ?? []
    }

    // MARK: Opening and closing

    static var cli: URL { Bundle.main.bundleURL.appendingPathComponent("Contents/MacOS/aurex-cli") }

    func open(_ dir: URL, creating: Bool = false, then setUp: String? = nil) async {
        if case .opening = phase { return }
        close()
        phase = .opening(dir.deletingPathExtension().lastPathComponent)
        await stopping?.value
        do {
            if creating {
                try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
            } else if !Server.isDatabase(dir) {
                forget(dir)
                throw Failure(message: "“\(dir.lastPathComponent)” is not an AUREX database. A database is a folder that contains a file named data.aurex.")
            }
            let (c, hello, s) = try await Server.open(dir, cli: Self.cli)
            server = s
            pages = c
            if let setUp, let e = try await c.exec(setUp).error { throw Failure(message: e) }
            (agent, branch, directory, page) = (hello.agent, hello.branch, dir, .overview)
            try await loadShared()
            restore()
            phase = .open
            UserDefaults.standard.set(dir.path, forKey: "last")
            revision += 1
            watch()
            recent = Array(([dir] + recent.filter { $0.path != dir.path }).prefix(8))
            UserDefaults.standard.set(recent.map(\.path), forKey: "recent")
            await loadReview()
        } catch {
            close()
            problem = error.localizedDescription
        }
    }

    /// What is open is remembered. Quitting also remembers the database.
    func close(quitting: Bool = false) {
        watcher?.cancel()
        if phase == .open { remember() }
        if !quitting { UserDefaults.standard.removeObject(forKey: "last") }
        pages?.close()
        background?.close()
        queries.values.forEach { $0.close() }
        if let server {
            // It may have much to save. Nothing waits for that here: the window would hang.
            server.letGo()
            if !quitting { stopping = Task.detached { server.stop() } }
        }
        (pages, background, server, directory, cost) = (nil, nil, nil, nil, 0)
        (branches, agents, collections, queries, views, counts) = ([], [], [], [:], [], [:])
        (tabs, preview, page, toast, drafts) = ([.overview], nil, .overview, nil, [])
        (stale, disputed, claim, trail, centre, asOf, form, searching) = ([], [], nil, [], nil, nil, nil, false)
        (looks, cameFrom, widths, saved, remembered) = ([:], [], [:], [], nil)
        phase = .closed
    }

    // MARK: What was open

    private var remembered: SavedSession?
    private func key(_ what: String) -> String { "\(what) \(directory?.standardizedFileURL.path ?? "")" }

    private static func encode(_ p: Page) -> String {
        switch p {
        case .collection(let n): return "collection:" + n
        case .view(let n): return "view:" + n
        case .query(let n): return "query:\(n)"
        default: return "\(p)"
        }
    }
    private static func decode(_ s: String) -> Page? {
        if s.hasPrefix("collection:") { return .collection(String(s.dropFirst(11))) }
        if s.hasPrefix("view:") { return .view(String(s.dropFirst(5))) }
        if s.hasPrefix("query:") { return Int(s.dropFirst(6)).map(Page.query) }
        return [.overview, .review, .claims, .decisions, .relations, .branches, .tasks, .health].first { "\($0)" == s }
    }

    private func remember() {
        guard directory != nil else { return }
        let editors = tabs.compactMap { t -> SavedSession.Editor? in
            guard case .query(let n) = t, let q = queries[n] else { return nil }
            return .init(number: n, text: q.text, name: q.name, file: q.file?.path)
        }
        let now = SavedSession(tabs: tabs.map(Self.encode), page: Self.encode(page ?? .overview), preview: preview.map(Self.encode),
                               editors: editors, looks: looks, widths: widths)
        guard now != remembered, let data = try? JSONEncoder().encode(now) else { return }
        remembered = now
        UserDefaults.standard.set(data, forKey: key("session"))
    }

    private func restore() {
        let d = JSONDecoder()
        saved = UserDefaults.standard.data(forKey: key("saved")).flatMap { try? d.decode([SavedQuery].self, from: $0) } ?? []
        guard let s = UserDefaults.standard.data(forKey: key("session")).flatMap({ try? d.decode(SavedSession.self, from: $0) }) else { return }
        (looks, widths) = (s.looks, s.widths)
        for e in s.editors {
            let q = QueryTab(e.number, store: self, text: e.text)
            (q.name, q.file) = (e.name, e.file.map { URL(fileURLWithPath: $0) })
            q.stored = e.name.flatMap { n in saved.first { $0.name == n }?.text } ?? q.file.flatMap { try? String(contentsOf: $0, encoding: .utf8) }
            queries[e.number] = q
            lastQuery = max(lastQuery, e.number)
        }
        let open = s.tabs.compactMap(Self.decode).filter { p in
            switch p {
            case .collection(let n): return collections.contains { $0.name == n }
            case .view(let n): return views.contains { $0.name == n }
            case .query(let n): return queries[n] != nil
            default: return true
            }
        }
        guard !open.isEmpty else { return }
        tabs = open
        preview = s.preview.flatMap(Self.decode).flatMap { open.contains($0) ? $0 : nil }
        page = Self.decode(s.page).flatMap { open.contains($0) ? $0 : nil } ?? open[0]
    }

    // MARK: Saved queries

    private func keepSaved(_ all: [SavedQuery]) {
        saved = all.sorted { $0.name.localizedStandardCompare($1.name) == .orderedAscending }
        if let data = try? JSONEncoder().encode(saved) { UserDefaults.standard.set(data, forKey: key("saved")) }
    }

    func save(_ q: QueryTab, as name: String) {
        keepSaved(saved.filter { $0.name != name } + [SavedQuery(name: name, text: q.text)])
        (q.name, q.file, q.stored) = (name, nil, q.text)
        objectWillChange.send()
    }

    func rename(saved old: String, to new: String) {
        guard old != new, let x = saved.first(where: { $0.name == old }) else { return }
        keepSaved(saved.filter { $0.name != old && $0.name != new } + [SavedQuery(name: new, text: x.text)])
        for q in queries.values where q.name == old { q.name = new }
    }

    func remove(saved name: String) {
        keepSaved(saved.filter { $0.name != name })
        for q in queries.values where q.name == name { (q.name, q.stored) = (nil, nil) }
    }

    /// Goes to a saved query's tab, or opens one.
    func open(saved x: SavedQuery) {
        if let q = queries.values.first(where: { $0.name == x.name }) { page = .query(q.number); return }
        let q = newQuery(x.text)
        (q.name, q.stored) = (x.name, x.text)
    }

    func open(file: URL) {
        if let q = queries.values.first(where: { $0.file == file }) { page = .query(q.number); return }
        do {
            let q = newQuery(try String(contentsOf: file, encoding: .utf8))
            (q.file, q.stored) = (file, q.text)
        } catch { problem = "“\(file.lastPathComponent)” could not be read: \(error.localizedDescription)" }
    }

    func reopen() async {
        if let directory { await open(directory) }
    }

    func forget(_ dir: URL) {
        recent.removeAll { $0.path == dir.path }
        UserDefaults.standard.set(recent.map(\.path), forKey: "recent")
    }

    // MARK: Changes made by others

    /// Every commit writes to the log and reading never does, so its files tell whether
    /// anything has changed, at almost no cost.
    private func fingerprint() -> [String] {
        guard let log = directory?.appendingPathComponent("wal") else { return [] }
        let keys: Set<URLResourceKey> = [.contentModificationDateKey, .fileSizeKey]
        let files = (try? FileManager.default.contentsOfDirectory(at: log, includingPropertiesForKeys: Array(keys))) ?? []
        return files.map { f in
            let v = try? f.resourceValues(forKeys: keys)
            return "\(f.lastPathComponent) \(v?.fileSize ?? 0) \(v?.contentModificationDate?.timeIntervalSince1970 ?? 0)"
        }.sorted()
    }

    private func watch() {
        seen = fingerprint()
        watcher = Task { [weak self] in
            while !Task.isCancelled {
                try? await Task.sleep(nanoseconds: 1_000_000_000)
                guard let self, !Task.isCancelled else { return }
                if self.phase == .open { self.remember() }
                // Others may write all the time. Most of it is left for the user's own work.
                let rest = min(max(self.cost * 10, NSApp.occlusionState.contains(.visible) ? 0 : 5), 30)
                if self.reloaded.timeIntervalSinceNow < -rest { await self.refreshIfChanged() }
            }
        }
    }

    func refreshIfChanged() async {
        if phase == .open && fingerprint() != seen { await refresh() }
    }

    // MARK: Moving around

    /// Shows a claim, from anywhere.
    func show(claim c: Claim) {
        if page != .claims && page != .decisions { page = c.isDecision ? .decisions : .claims }
        if let from = claim, from != c.id { trail.append(from) }
        claim = c.id
    }

    /// Chooses a claim from the list, which begins a new trail.
    func choose(claim id: String?) { (claim, trail) = (id, []) }
    func back() { if let last = trail.popLast() { claim = last } }

    /// Shows some records of a collection, remembering where this came from.
    func follow(to name: String, _ filters: [Filter]) {
        if case .collection(let here) = page { cameFrom = (cameFrom + [Place(name: here, look: looks[here] ?? Look(), to: name)]).suffix(50) }
        looks[name] = Look(filters: filters)
        page = .collection(name)
    }

    func followBack() {
        guard let p = cameFrom.popLast(), collections.contains(where: { $0.name == p.name }) else { return }
        looks[p.name] = p.look
        page = .collection(p.name)
    }

    func show(entity: String) { (page, centre) = (.relations, entity) }

    // MARK: Pages

    /// Runs statements that only read, and returns the last result.
    func read(_ aql: String, _ args: [Value] = []) async throws -> ResultSet {
        let all = try await readAll(aql, args)
        return all.last ?? ResultSet(json: [:])
    }

    func readAll(_ aql: String, _ args: [Value] = []) async throws -> [ResultSet] {
        guard let pages else { throw Failure(message: "No database is open.") }
        waiting += 1
        watchSlowness()
        defer { waiting -= 1; watchSlowness() }
        do {
            let r = try await pages.exec(aql, args)
            if let e = r.error { throw Failure(message: e) }
            // Setting them redraws everything, even to what they were.
            if r.agent != agent { agent = r.agent }
            if r.branch != branch { branch = r.branch }
            lastTime = r.milliseconds
            return r.results
        } catch let e as Failure where e.lostConnection {
            if self.pages === pages { phase = .lost(e.message) }
            throw e
        }
    }

    private func watchSlowness() {
        slowness?.cancel()
        if waiting == 0 { if slow { slow = false }; return }
        slowness = Task { [weak self] in
            try? await Task.sleep(nanoseconds: 700_000_000)
            if !Task.isCancelled { self?.slow = true }
        }
    }

    /// Stops what the pages are waiting for.
    func stop() { pages?.stop() }

    /// Adds rows to a collection, all or none, in a session of its own. Returns why not.
    func add(_ rows: [[Value]], to collection: String, fields: [Field], progress: @escaping (Int) -> Bool) async -> String? {
        if let q = queries.values.first(where: \.blocking) {
            return "Query \(q.number) has a transaction open. Commit it or roll it back first."
        }
        do {
            guard let dir = directory, let (c, _) = try await Connection.open(dir) else { return "The database engine is no longer running." }
            // Without a COMMIT, closing it discards everything.
            defer { c.close() }
            func run(_ aql: String, _ args: [Value] = []) async throws {
                if let e = try await c.exec(aql, args).error { throw Failure(message: e) }
            }
            try await run(position + "; BEGIN")
            let names = fields.map { AQL.name($0.name) }
            var at = 0
            while at < rows.count {
                let some = rows[at..<min(at + 500, rows.count)]
                var n = 0
                let records = some.map { _ in "{" + names.map { n += 1; return "\($0): $\(n)" }.joined(separator: ", ") + "}" }
                try await run("INSERT INTO \(AQL.name(collection)) " + records.joined(separator: ", "), some.flatMap { $0 })
                at += some.count
                if !progress(at) { return "Stopped. Nothing was added." }
            }
            try await run("COMMIT")
            await refresh()
            toast = Toast(text: "\(rows.count) \(rows.count == 1 ? "row" : "rows") added to \(collection)", notes: [])
            return nil
        } catch { return error.localizedDescription.capitalizedFirst }
    }

    /// Runs statements that change something, shows the outcome and reloads the pages.
    /// Returns whether they succeeded.
    @discardableResult
    func change(_ aql: String, _ args: [Value] = [], quiet: Bool = false) async -> Bool {
        if let q = queries.values.first(where: \.blocking) {
            problem = "Query \(q.number) has a transaction open. Commit it or roll it back first."
            return false
        }
        do {
            let r = try await readAll(aql, args)
            if !quiet, let last = r.last {
                toast = Toast(text: last.message.capitalizedFirst, notes: r.flatMap(\.notices))
            }
            await refresh()
            return true
        } catch {
            if case .lost = phase { return false }
            problem = error.localizedDescription.capitalizedFirst
            // Statements before the failure may have been saved.
            await refresh()
            return false
        }
    }

    func refresh() async {
        guard phase == .open else { return }
        // Noted first, so that a change made while loading is noticed afterwards.
        seen = fingerprint()
        let start = Date()
        do { try await loadShared() } catch {
            if phase == .open { problem = error.localizedDescription }
        }
        revision += 1 // the page need not wait for the rest
        await loadReview()
        reloaded = Date()
        cost = reloaded.timeIntervalSince(start)
    }

    private func loadShared() async throws {
        let r = try await readAll("INSPECT BRANCHES; INSPECT AGENTS; INSPECT COLLECTIONS; INSPECT VIEWS")
        guard r.count == 4 else { return }
        branches = r[0].records.map(Branch.init)
        agents = r[1].records.map(Agent.init)
        collections = r[2].records.map(Collection.init)
        views = r[3].records.map(Shown.init)
        for case .view(let name) in tabs where !views.contains(where: { $0.name == name }) { close(tab: .view(name)) }
        for case .collection(let name) in tabs where !collections.contains(where: { $0.name == name }) { close(tab: .collection(name)) }
    }

    /// Finds the claims that need review, for which every claim has to be looked at.
    private func loadReview() async {
        guard phase == .open, let dir = directory else { return }
        if background == nil { background = (try? await Connection.open(dir))?.0 }
        guard let c = background else { return }
        let counted = collections.prefix(200).map(\.name)
        guard let r = try? await c.exec(position + "; INSPECT CONFLICTS; RECALL * WHERE state = \"stale\" INCLUDE STALE LIMIT 200"
            + counted.map { "; FIND COUNT(*) IN \(AQL.name($0))" }.joined()) else {
            if background === c { background = nil } // to be tried again
            return
        }
        guard dir == directory, r.error == nil, r.results.count == 4 + counted.count else { return }
        let n = Dictionary(uniqueKeysWithValues: zip(counted, r.results[4...]).map { ($0, Int($1.rows.first?.first?.number ?? 0)) })
        if n != counts { counts = n }
        let d = r.results[2].records.map(Claim.init), s = r.results[3].records.map(Claim.init)
        if d != disputed { disputed = d }
        if s != stale { stale = s }
    }

    func use(branch: String) async { await move("USE BRANCH \(AQL.name(branch))") }
    func use(agent: String) async { await move("USE AGENT \(AQL.name(agent))") }

    /// Every session goes to the same agent and branch.
    private func move(_ aql: String) async {
        if await change(aql, quiet: true) { await followPages() }
    }

    /// Statements that take a session to where the pages are.
    var position: String { "USE AGENT \(AQL.name(agent)); USE BRANCH \(AQL.name(branch))" }

    /// After a change made by a page, such as creating a branch.
    func followPages() async { for q in queries.values { await q.follow() } }

    /// After a query, which may have moved to another agent or branch.
    func follow(agent a: String, branch b: String) async {
        if a != agent || b != branch {
            _ = try? await readAll("USE AGENT \(AQL.name(a)); USE BRANCH \(AQL.name(b))")
            await followPages()
        }
        await refresh()
    }

    func lost(_ message: String) { phase = .lost(message) }

    // MARK: Tabs

    private func addTab(_ p: Page) {
        if case .query = p { tabs.append(p); return }
        if let old = preview, let i = tabs.firstIndex(of: old) { tabs[i] = p } else { tabs.append(p) }
        preview = p
    }

    func keep(tab: Page?) { if preview == tab { preview = nil } }

    func close(tab: Page) {
        guard let i = tabs.firstIndex(of: tab) else { return }
        if case .query(let n) = tab { queries.removeValue(forKey: n)?.close() }
        if preview == tab { preview = nil }
        tabs.remove(at: i)
        if tabs.isEmpty { tabs = [.overview] }
        if page == tab || page == nil { page = tabs[min(i, tabs.count - 1)] }
    }

    func closeOthers(than tab: Page) { for t in tabs where t != tab { askToClose(t) } }

    /// Goes to the tab after this one, or before it, and round at the ends.
    func step(_ by: Int) {
        guard let page, let i = tabs.firstIndex(of: page) else { return }
        self.page = tabs[(i + by + tabs.count) % tabs.count]
    }

    /// Whether a tab has something that is not saved.
    func unsaved(_ t: Page) -> Bool {
        if case .query(let n) = t { return queries[n].map { q in q.inTransaction || q.stored.map { $0 != q.text } ?? false } ?? false }
        return drafts.contains(t)
    }

    @discardableResult
    func newQuery(_ text: String = "") -> QueryTab {
        lastQuery += 1
        let q = QueryTab(lastQuery, store: self, text: text)
        queries[lastQuery] = q
        page = .query(lastQuery)
        return q
    }

    func remember(_ statements: String) {
        guard statements.utf8.count < 100_000 else { return }
        history = Array(([statements] + history.filter { $0 != statements }).prefix(100))
        UserDefaults.standard.set(history, forKey: "history")
    }

    func title(_ p: Page) -> String {
        switch p {
        case .overview: return "Dashboard"
        case .review: return "Review"
        case .claims: return "Claims"
        case .decisions: return "Decisions"
        case .relations: return "Relations"
        case .branches: return "Branches"
        case .tasks: return "Tasks and Agents"
        case .health: return "Health"
        case .collection(let n), .view(let n): return n
        case .query(let n): return queries[n]?.title ?? "Query \(n)"
        }
    }

    func symbol(_ p: Page) -> String {
        switch p {
        case .overview: return "gauge.with.dots.needle.33percent"
        case .review: return "checklist"
        case .claims: return "text.quote"
        case .decisions: return "signpost.right"
        case .relations: return "point.3.connected.trianglepath.dotted"
        case .branches: return "arrow.triangle.branch"
        case .tasks: return "person.2"
        case .health: return "stethoscope"
        case .collection: return "tablecells"
        case .view: return "eye"
        case .query: return "terminal"
        }
    }
}

extension String {
    /// For messages that begin a line. Ids such as k1 stay as they are.
    var capitalizedFirst: String {
        guard let word = split(separator: " ", maxSplits: 1).first, !word.contains(where: { $0.isNumber || $0 == "." || $0 == "(" }) else { return self }
        return prefix(1).uppercased() + dropFirst()
    }

    /// Times are stored to the nanosecond, which is seldom worth reading.
    var shortTimes: String { replacingOccurrences(of: ".000000000Z", with: "Z") }
}
