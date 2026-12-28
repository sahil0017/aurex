import SwiftUI
import UniformTypeIdentifiers

@main struct AurexApp: App {
    @NSApplicationDelegateAdaptor private var delegate: Delegate
    @StateObject private var store = Store()

    var body: some Scene {
        Window("AUREX", id: "main") {
            RootView()
                .environmentObject(store)
                .frame(minWidth: 860, minHeight: 540)
                .onAppear {
                    delegate.attach(store)
                    #if SNAPSHOT
                    Snapshot.start(store)
                    #else
                    store.openLast()
                    #endif
                }
        }
        .defaultSize(width: 1180, height: 760)
        .commands {
            CommandGroup(replacing: .newItem) {
                Button("New Database…") { store.chooseNew() }.keyboardShortcut("n")
                Button("Open Database…") { store.chooseExisting() }.keyboardShortcut("o")
                Menu("Open Recent") {
                    ForEach(store.recent, id: \.path) { dir in
                        Button(dir.path) { Task { await store.open(dir) } }
                    }
                }
                .disabled(store.recent.isEmpty)
                Divider()
                Button("Open Query File…") { store.chooseQueryFile() }.keyboardShortcut("o", modifiers: [.command, .shift]).disabled(store.phase != .open)
                Divider()
                Button("Close Database") { if store.mayLeave("Close the database") { store.close() } }.disabled(store.phase == .closed)
            }
            CommandGroup(replacing: .saveItem) {
                Button("Close Tab") { if store.phase == .open, let p = store.page, store.tabs != [.overview] { store.askToClose(p) } else { NSApp.keyWindow?.performClose(nil) } }
                    .keyboardShortcut("w")
            }
            CommandMenu("Database") {
                Button("New Query") { store.newQuery() }.keyboardShortcut("t").disabled(store.phase != .open)
                Button("Go to Anything…") { store.searching.toggle() }.keyboardShortcut("k").disabled(store.phase != .open)
                Button("New Claim…") { store.form = .claim }.keyboardShortcut("n", modifiers: [.command, .shift])
                    .disabled(store.phase != .open || !store.canWrite)
                Divider()
                Button("Refresh") { Task { await store.refresh() } }.keyboardShortcut("r")
                Divider()
                Button("Dashboard") { store.page = .overview }.keyboardShortcut("1")
                Button("Review") { store.page = .review }.keyboardShortcut("2")
                Button("Claims") { store.page = .claims }.keyboardShortcut("3")
                Button("Relations") { store.page = .relations }.keyboardShortcut("4")
            }
        }
    }
}

@MainActor final class Delegate: NSObject, NSApplicationDelegate {
    weak var store: Store?
    func applicationShouldTerminateAfterLastWindowClosed(_ app: NSApplication) -> Bool { true }
    func applicationWillTerminate(_ n: Notification) { store?.close(quitting: true) }
    private var asked = false

    /// The close button quits, so it asks first, while there is still a window to return to.
    func attach(_ s: Store) {
        store = s
        DispatchQueue.main.async {
            let b = NSApp.windows.first { $0.identifier?.rawValue.contains("main") == true }?.standardWindowButton(.closeButton)
            b?.target = self
            b?.action = #selector(self.closeWindow)
        }
    }

    @objc private func closeWindow(_ b: NSButton) {
        guard store?.mayLeave("Quit") != false else { return }
        asked = true
        b.window?.close()
    }

    func applicationShouldTerminate(_ app: NSApplication) -> NSApplication.TerminateReply {
        asked || store?.mayLeave("Quit") != false ? .terminateNow : .terminateCancel
    }
    func applicationDidBecomeActive(_ n: Notification) {
        // Agents may have changed something meanwhile.
        if let store { Task { await store.refreshIfChanged() } }
    }
}

extension Store {
    /// Asks before losing changes. Text in editors is kept, so it is not lost.
    func mayLeave(_ what: String) -> Bool {
        var loss: [String] = []
        if !drafts.isEmpty { loss.append("Changes to \(drafts.map(title).sorted().joined(separator: ", ")) are not saved and will be lost.") }
        for q in queries.values where q.inTransaction { loss.append("The transaction in \(q.title) will be rolled back.") }
        guard !loss.isEmpty else { return true }
        let a = NSAlert()
        a.messageText = what + "?"
        a.informativeText = loss.joined(separator: "\n")
        a.addButton(withTitle: what)
        a.addButton(withTitle: "Cancel")
        return a.runModal() == .alertFirstButtonReturn
    }

    /// Opens the database that was open when the app last quit.
    func openLast() {
        guard phase == .closed, let p = UserDefaults.standard.string(forKey: "last"), Server.isDatabase(URL(fileURLWithPath: p)) else { return }
        Task { await open(URL(fileURLWithPath: p)) }
    }

    private func ask(_ title: String, _ button: String, _ name: String) -> String? {
        let a = NSAlert(), f = NSTextField(frame: NSRect(x: 0, y: 0, width: 260, height: 24))
        a.messageText = title
        a.addButton(withTitle: button)
        a.addButton(withTitle: "Cancel")
        f.stringValue = name
        a.accessoryView = f
        a.window.initialFirstResponder = f
        guard a.runModal() == .alertFirstButtonReturn else { return nil }
        let n = f.stringValue.trimmingCharacters(in: .whitespacesAndNewlines)
        return n.isEmpty ? nil : n
    }

    private func mayReplace(_ name: String) -> Bool {
        guard saved.contains(where: { $0.name == name }) else { return true }
        let a = NSAlert()
        a.messageText = "Replace the saved query “\(name)”?"
        a.addButton(withTitle: "Replace")
        a.addButton(withTitle: "Cancel")
        return a.runModal() == .alertFirstButtonReturn
    }

    /// Saves to where the query came from, or asks for a name if it is new.
    func askToSave(_ q: QueryTab, new: Bool = false) {
        if !new, let f = q.file { write(q, f) }
        else if !new, let n = q.name { save(q, as: n) }
        else if let n = ask("Save this query as", "Save", q.name ?? ""), n == q.name || mayReplace(n) { save(q, as: n) }
    }

    func askToRename(_ x: SavedQuery) {
        if let n = ask("Rename “\(x.name)”", "Rename", x.name), n == x.name || mayReplace(n) { rename(saved: x.name, to: n) }
    }

    func saveToFile(_ q: QueryTab) {
        let p = NSSavePanel()
        p.nameFieldStringValue = q.file?.lastPathComponent ?? (q.name ?? "query-\(q.number)") + ".aql"
        if p.runModal() == .OK, let url = p.url { write(q, url) }
    }

    func write(_ q: QueryTab, _ url: URL) {
        do {
            try q.text.write(to: url, atomically: true, encoding: .utf8)
            (q.file, q.name, q.stored) = (url, nil, q.text)
        } catch { problem = "“\(url.lastPathComponent)” could not be saved: \(error.localizedDescription)" }
    }

    func chooseQueryFile() {
        let p = NSOpenPanel()
        p.allowsMultipleSelection = true
        p.allowedContentTypes = [.plainText] + ["aql", "sql"].compactMap { UTType(filenameExtension: $0) }
        if p.runModal() == .OK { p.urls.forEach(open(file:)) }
    }

    func export(_ r: ResultSet, named name: String) {
        let p = NSSavePanel()
        p.nameFieldStringValue = name + ".csv"
        guard p.runModal() == .OK, let url = p.url else { return }
        do { try r.csv.write(to: url, atomically: true, encoding: .utf8) } catch { problem = error.localizedDescription }
    }

    /// Closes a tab, asking first if something in it would be lost.
    func askToClose(_ t: Page) {
        var loss: String?
        if case .query(let n) = t, let q = queries[n], q.unsaved {
            loss = q.inTransaction ? "Its transaction will be rolled back." : q.stored != nil ? "It has changes that are not saved." : "It has statements that were never executed."
        }
        if drafts.contains(t) { loss = "It has changes that are not saved." }
        if let loss {
            let a = NSAlert()
            a.messageText = "Close \(title(t))?"
            a.informativeText = loss
            a.addButton(withTitle: "Close")
            a.addButton(withTitle: "Cancel")
            guard a.runModal() == .alertFirstButtonReturn else { return }
        }
        drafts.remove(t)
        close(tab: t)
    }

    func chooseExisting() {
        let p = NSOpenPanel()
        p.canChooseDirectories = true
        p.canChooseFiles = false
        p.message = "Choose a database folder."
        p.prompt = "Open"
        if p.runModal() == .OK, let dir = p.url { Task { await open(dir) } }
    }

    func chooseNew() {
        let p = NSSavePanel()
        p.title = "New Database"
        p.nameFieldLabel = "Name:"
        p.nameFieldStringValue = "knowledge.aurexdb"
        p.message = "The database is kept in a folder with this name."
        p.prompt = "Create"
        guard p.runModal() == .OK, let dir = p.url else { return }
        // The panel offers to replace, which must never silently happen to data.
        if FileManager.default.fileExists(atPath: dir.path) {
            problem = "“\(dir.lastPathComponent)” already exists. Choose another name, or open it instead."
            return
        }
        Task { await open(dir, creating: true) }
    }

    func openSample() {
        let support = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
        let dir = support.appendingPathComponent("AUREX/Sample.aurexdb")
        let script = Bundle.main.url(forResource: "Sample", withExtension: "aql").flatMap { try? String(contentsOf: $0, encoding: .utf8) }
        let exists = Server.isDatabase(dir)
        Task { await open(dir, creating: !exists, then: exists ? nil : script) }
    }
}

struct RootView: View {
    @EnvironmentObject var store: Store

    var body: some View {
        Group {
            switch store.phase {
            case .closed: Welcome()
            case .opening(let name):
                VStack(spacing: 12) { ProgressView(); Text("Opening \(name)…").foregroundStyle(.secondary) }
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            case .open: Workspace()
            case .lost(let message):
                ContentUnavailableView {
                    Label("Connection lost", systemImage: "bolt.horizontal.circle")
                } description: { Text(message) } actions: {
                    Button("Reconnect") { Task { await store.reopen() } }.buttonStyle(.borderedProminent)
                    Button("Close Database") { store.close() }
                }
            }
        }
        .alert("That didn’t work", isPresented: Binding(get: { store.problem != nil }, set: { if !$0 { store.problem = nil } })) {
            Button("OK") {}
        } message: { Text(store.problem ?? "") }
    }
}

struct Welcome: View {
    @EnvironmentObject var store: Store

    var body: some View {
        HStack(spacing: 0) {
            VStack(spacing: 14) {
                Image(nsImage: NSApp.applicationIconImage).resizable().frame(width: 112, height: 112).accessibilityHidden(true)
                Text("AUREX").font(.largeTitle.weight(.semibold))
                Text("Knowledge, and the reasons for it").foregroundStyle(.secondary)
                VStack(spacing: 8) {
                    Button { store.chooseExisting() } label: { Text("Open Database…").frame(width: 190) }
                        .buttonStyle(.borderedProminent)
                    Button { store.chooseNew() } label: { Text("New Database…").frame(width: 190) }
                    Button { store.openSample() } label: { Text("Explore a Sample").frame(width: 190) }
                }
                .controlSize(.large)
                .padding(.top, 10)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            if !store.recent.isEmpty {
                Divider()
                List {
                    Section("Recent") {
                        ForEach(store.recent, id: \.path) { dir in
                            Button { Task { await store.open(dir) } } label: {
                                VStack(alignment: .leading, spacing: 2) {
                                    Text(dir.deletingPathExtension().lastPathComponent)
                                    Text(dir.deletingLastPathComponent().path).font(.caption).foregroundStyle(.secondary)
                                        .lineLimit(1).truncationMode(.head)
                                }
                                .frame(maxWidth: .infinity, alignment: .leading).contentShape(Rectangle())
                            }
                            .buttonStyle(.plain)
                            .padding(.vertical, 3)
                            .contextMenu { Button("Remove from List") { store.forget(dir) } }
                        }
                    }
                }
                .frame(width: 320)
            }
        }
    }
}

/// The objects in the database, as a tree.
struct Sidebar: View {
    @EnvironmentObject var store: Store
    @State private var filter = ""
    @State private var opened: Set<String> = ["collections", "saved", "knowledge", "agents"]
    @State private var dropping: Collection?

    var body: some View {
        VStack(spacing: 0) {
            List(selection: $store.page) {
                row(.overview)
                row(.review, badge: store.stale.count + store.disputed.count)
                branch("collections", "Collections (\(store.collections.count))", "cylinder.split.1x2") {
                    ForEach(store.collections.filter { filter.isEmpty || $0.name.localizedCaseInsensitiveContains(filter) }) { collection($0) }
                }
                .contextMenu { Button("New Collection…") { store.form = .collection } }
                if !store.saved.isEmpty {
                    branch("saved", "Saved Queries (\(store.saved.count))", "bookmark") {
                        ForEach(store.saved) { x in
                            Label(x.name, systemImage: "terminal").lineLimit(1).frame(maxWidth: .infinity, alignment: .leading).contentShape(Rectangle())
                                .onTapGesture { store.open(saved: x) }
                                .accessibilityAddTraits(.isButton)
                                .contextMenu {
                                    Button("Open") { store.open(saved: x) }
                                    Button("Rename…") { store.askToRename(x) }
                                    Button("Delete", role: .destructive) { store.remove(saved: x.name) }
                                }
                        }
                    }
                }
                branch("knowledge", "Knowledge", "brain") {
                    row(.claims); row(.decisions); row(.relations)
                }
                branch("agents", "Agents and Branches", "person.2") {
                    row(.tasks)
                    row(.branches, badge: store.openBranches.count)
                }
                row(.health)
            }
            .environment(\.defaultMinListRowHeight, 22)
            Divider()
            HStack(spacing: 6) {
                Image(systemName: "line.3.horizontal.decrease").foregroundStyle(.secondary)
                TextField("Filter", text: $filter, prompt: Text("Filter collections")).textFieldStyle(.plain)
                Menu {
                    ForEach(Store.Form.allCases) { f in Button(f.rawValue + "…") { store.form = f } }
                } label: { Image(systemName: "plus") }.menuStyle(.borderlessButton).menuIndicator(.hidden).fixedSize().accessibilityLabel("Create")
            }
            .font(.callout).padding(.horizontal, 10).frame(height: 28)
        }
        .confirmationDialog("Delete the collection \(dropping?.name ?? "") and all its records?", isPresented: Binding(get: { dropping != nil }, set: { if !$0 { dropping = nil } }), presenting: dropping) { c in
            Button("Delete Collection", role: .destructive) { Task { await store.change("DROP COLLECTION \(AQL.name(c.name))") } }
        } message: { _ in Text("This cannot be undone.") }
    }

    /// The tag must come last, or the row cannot be chosen.
    private func row(_ p: Page, badge: Int = 0) -> some View { Label(store.title(p), systemImage: store.symbol(p)).lineLimit(1).badge(badge).tag(p) }

    private func branch<V: View>(_ id: String, _ title: String, _ symbol: String, page: Page? = nil, @ViewBuilder _ content: @escaping () -> V) -> some View {
        DisclosureGroup(isExpanded: Binding(get: { opened.contains(id) }, set: { if $0 { opened.insert(id) } else { opened.remove(id) } }), content: content) {
            // The heading is a row of its own, so it is what can be chosen.
            if let page { Label(title, systemImage: symbol).lineLimit(1).tag(page) } else { Label(title, systemImage: symbol).lineLimit(1) }
        }
    }

    private func collection(_ c: Collection) -> some View {
        branch("c " + c.name, c.name, "tablecells", page: .collection(c.name)) {
            branch("f " + c.name, "Fields (\(c.fields.count))", "list.bullet") {
                ForEach(c.fields) { f in
                    HStack(spacing: 5) {
                        Image(systemName: f.primaryKey ? "key.fill" : f.references.isEmpty ? "minus" : "link").font(.caption2)
                            .foregroundStyle(f.primaryKey ? Color.orange : .secondary).frame(width: 14)
                        Text(f.name)
                        Text(f.type.lowercased()).font(.caption).foregroundStyle(.secondary)
                    }
                    .lineLimit(1).help(f.references.isEmpty ? f.name : "\(f.name) refers to \(f.references)")
                }
            }
            if !c.indexes.isEmpty {
                branch("i " + c.name, "Indexes (\(c.indexes.count))", "bolt") {
                    ForEach(c.indexes) { x in
                        HStack(spacing: 5) { Text(x.name); Text(x.fields).font(.caption).foregroundStyle(.secondary) }.lineLimit(1)
                    }
                }
            }
        }
        .contextMenu {
            let n = AQL.short(c.name), fields = c.fields.map { AQL.short($0.name) }
            Button("View Data") { store.page = .collection(c.name) }
            Button("Query Tool") { store.newQuery("FIND RECORDS IN \(n) LIMIT 100;") }
            Menu("Scripts") {
                Button("Create") { store.newQuery(c.definition) }
                Button("Find") { store.newQuery("FIND \(fields.joined(separator: ", "))\n  IN \(n)\n  WHERE \(fields[0]) = ?;") }
                Button("Insert") { store.newQuery("INSERT INTO \(n) {\n  " + fields.map { $0 + ": ?" }.joined(separator: ",\n  ") + "\n};") }
                Button("Update") { store.newQuery("UPDATE \(n)\n  SET \(fields.last ?? "") = ?\n  WHERE \(fields[0]) = ?;") }
                Button("Remove") { store.newQuery("REMOVE FROM \(n)\n  WHERE \(fields[0]) = ?;") }
            }
            Divider()
            Button("Delete Collection…") { dropping = c }.disabled(store.branch != "main")
        }
    }
}

private struct TabActive: EnvironmentKey { static let defaultValue = true }
extension EnvironmentValues {
    /// Whether the tab a view is in is the one being looked at. Others wait to reload.
    var tabActive: Bool { get { self[TabActive.self] } set { self[TabActive.self] = newValue } }
}

struct TabStrip: View {
    @EnvironmentObject var store: Store
    var body: some View {
        HStack(spacing: 0) {
            ScrollView(.horizontal, showsIndicators: false) {
                HStack(spacing: 0) {
                    ForEach(store.tabs, id: \.self) { t in
                        let on = t == store.page
                        HStack(spacing: 6) {
                            Image(systemName: store.symbol(t)).font(.caption).foregroundStyle(.secondary)
                            Text(store.title(t)).font(.callout).italic(store.preview == t).lineLimit(1)
                            Button { store.askToClose(t) } label: { Image(systemName: "xmark").font(.system(size: 8, weight: .bold)).frame(width: 14, height: 14).contentShape(Rectangle()) }
                                .buttonStyle(.plain).foregroundStyle(.secondary).accessibilityLabel("Close \(store.title(t))")
                        }
                        .padding(.horizontal, 10).frame(height: 28)
                        .background(on ? Color(nsColor: .textBackgroundColor) : .clear, ignoresSafeAreaEdges: [])
                        .overlay(alignment: .top) { if on { Rectangle().fill(Color.accentColor).frame(height: 2) } }
                        .overlay(alignment: .trailing) { Divider() }
                        .contentShape(Rectangle())
                        .simultaneousGesture(TapGesture(count: 2).onEnded { store.keep(tab: t) })
                        .onTapGesture { store.page = t }
                        .accessibilityAddTraits(on ? [.isButton, .isSelected] : .isButton)
                    }
                }
            }
            Button { store.newQuery() } label: { Image(systemName: "plus") }.buttonStyle(.borderless).padding(.horizontal, 10)
                .help("New query (⌘T)").accessibilityLabel("New query")
        }
        .background(.quaternary.opacity(0.35), ignoresSafeAreaEdges: [])
    }
}

struct StatusBar: View {
    @EnvironmentObject var store: Store
    var body: some View {
        HStack(spacing: 14) {
            HStack(spacing: 5) { Circle().fill(.green).frame(width: 6, height: 6); Text(store.sharesServer ? "Connected to a running server" : "Connected, serving this database") }
            Text("\(store.agent)@\(store.branch)").font(.caption.monospaced())
            if !store.canWrite { Text("read-only branch").foregroundStyle(.orange) }
            if store.queries.values.contains(where: \.inTransaction) { Text("transaction open").foregroundStyle(.orange) }
            if store.slow {
                HStack(spacing: 5) {
                    ProgressView().controlSize(.mini)
                    Text("Working…")
                    Button("Stop") { store.stop() }.buttonStyle(.link).font(.caption)
                }
            }
            Spacer()
            Text(store.directory?.path ?? "").truncationMode(.head).textSelection(.enabled)
        }
        .font(.caption).foregroundStyle(.secondary).lineLimit(1).padding(.horizontal, 10).frame(height: 22)
        .background(.quaternary.opacity(0.35))
    }
}

struct Workspace: View {
    @EnvironmentObject var store: Store

    var body: some View {
        NavigationSplitView {
            Sidebar().navigationSplitViewColumnWidth(min: 190, ideal: 230, max: 380)
        } detail: {
            VStack(spacing: 0) {
                TabStrip()
                Divider()
                // Every tab stays alive, so that what was typed or chosen in it remains.
                ZStack {
                    ForEach(store.tabs, id: \.self) { t in
                        let on = t == (store.page ?? .overview)
                        detail(t).frame(maxWidth: .infinity, maxHeight: .infinity)
                            .environment(\.tabActive, on).opacity(on ? 1 : 0).allowsHitTesting(on).disabled(!on).accessibilityHidden(!on)
                    }
                }
                .overlay(alignment: .bottom) { ToastView() }
                Divider()
                StatusBar()
            }
        }
        .navigationTitle(store.name)
        .toolbar {
            ToolbarItemGroup(placement: .primaryAction) {
                Button { store.newQuery() } label: { Label("Query Tool", systemImage: "terminal").labelStyle(.titleAndIcon) }.help("New query (⌘T)")
                Menu {
                    Section("Work on a branch") {
                        ForEach(store.openBranches) { b in
                            Toggle(b.name, isOn: Binding(get: { b.name == store.branch }, set: { _ in Task { await store.use(branch: b.name) } }))
                        }
                    }
                    Button("New Branch…") { store.form = .branch }
                } label: { Label(store.branch, systemImage: "arrow.triangle.branch").labelStyle(.titleAndIcon) }
                    .help("The branch you are reading and changing")
                Menu {
                    Section("Act as") {
                        ForEach(store.agents) { a in
                            Toggle(a.name, isOn: Binding(get: { a.name == store.agent }, set: { _ in Task { await store.use(agent: a.name) } }))
                        }
                    }
                } label: { Label(store.agent, systemImage: "person.crop.circle").labelStyle(.titleAndIcon) }
                    .help("The agent that changes are recorded under")
                Button { store.searching = true } label: { Label("Go to Anything", systemImage: "magnifyingglass") }
                    .help("Go to any page, claim, collection or action (⌘K)")
            }
        }
        .sheet(item: $store.form) { f in
            switch f {
            case .claim: NewClaim()
            case .decision: NewDecision()
            case .branch: NewBranch()
            case .collection: NewCollection()
            case .task: AssignTask()
            case .agent: NewAgent()
            case .connect: Connect(from: store.page == .relations ? store.centre ?? "" : "")
            }
        }
        .overlay {
            if store.searching {
                ZStack(alignment: .top) {
                    Color.black.opacity(0.18).ignoresSafeArea().onTapGesture { store.searching = false }.accessibilityHidden(true)
                    Palette().padding(.top, 70)
                }
            }
        }
    }

    @ViewBuilder private func detail(_ page: Page) -> some View {
        switch page {
        case .overview: Overview()
        case .claims: Claims(decisions: false)
        case .decisions: Claims(decisions: true)
        case .review: Review()
        case .relations: Relations()
        case .branches: Branches()
        case .tasks: Tasks()
        case .health: Health()
        case .query(let n): if let q = store.queries[n] { Query(tab: q) }
        case .collection(let name): if let c = store.collections.first(where: { $0.name == name }) { Records(collection: c) }
        }
    }
}
