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
                Button("Next Tab") { store.step(1) }.keyboardShortcut("]", modifiers: [.command, .shift]).disabled(store.phase != .open)
                Button("Previous Tab") { store.step(-1) }.keyboardShortcut("[", modifiers: [.command, .shift]).disabled(store.phase != .open)
                Divider()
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

    func export(_ r: ResultSet, named name: String, json: Bool = false) {
        let p = NSSavePanel()
        p.nameFieldStringValue = name + (json ? ".json" : ".csv")
        guard p.runModal() == .OK, let url = p.url else { return }
        do { try (json ? r.jsonText : r.csv).write(to: url, atomically: true, encoding: .utf8) } catch { problem = error.localizedDescription }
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
    @State private var chosen: URL?

    var body: some View {
        HStack(spacing: 0) {
            VStack(alignment: .leading, spacing: 0) {
                Image(nsImage: NSApp.applicationIconImage).resizable().frame(width: 72, height: 72).padding(.leading, -6).accessibilityHidden(true)
                Text("AUREX").font(.title.weight(.semibold)).padding(.top, 8)
                Text("Knowledge, and the reasons for it").foregroundStyle(.secondary)
                VStack(spacing: 2) {
                    action("Open Database…", "A folder on this Mac", "folder", "o") { store.chooseExisting() }
                    action("New Database…", "Start with an empty one", "plus.square", "n") { store.chooseNew() }
                    action("Explore a Sample", "Customers, orders and what is known of them", "sparkles.rectangle.stack", nil) { store.openSample() }
                }
                .padding(.top, 24).padding(.horizontal, -8)
                Spacer()
            }
            .padding(28).frame(width: 330).frame(maxHeight: .infinity)
            .background(.quaternary.opacity(0.3))
            Divider()
            VStack(alignment: .leading, spacing: 0) {
                Text("Recent databases").font(.callout.weight(.semibold)).foregroundStyle(.secondary).padding(.horizontal, 20).padding(.top, 28).padding(.bottom, 8)
                if store.recent.isEmpty {
                    Text("Databases you open are listed here.").foregroundStyle(.secondary).frame(maxWidth: .infinity, maxHeight: .infinity)
                } else {
                    List(store.recent, id: \.path, selection: $chosen) { dir in
                        HStack(spacing: 10) {
                            Image(systemName: "cylinder.split.1x2").font(.title3).foregroundStyle(.secondary).frame(width: 24)
                            VStack(alignment: .leading, spacing: 1) {
                                Text(dir.deletingPathExtension().lastPathComponent)
                                Text((dir.deletingLastPathComponent().path as NSString).abbreviatingWithTildeInPath).font(.caption).foregroundStyle(.secondary)
                                    .lineLimit(1).truncationMode(.head)
                            }
                            Spacer()
                        }
                        .padding(.vertical, 4).contentShape(Rectangle()).tag(dir)
                    }
                    .listStyle(.inset)
                    .contextMenu(forSelectionType: URL.self) { some in
                        if let dir = some.first {
                            Button("Open") { Task { await store.open(dir) } }
                            Button("Show in Finder") { NSWorkspace.shared.activateFileViewerSelecting([dir]) }
                            Button("Remove from List") { store.forget(dir) }
                        }
                    } primaryAction: { some in if let dir = some.first { Task { await store.open(dir) } } }
                    Text("Double-click to open").font(.caption).foregroundStyle(.secondary).padding(.horizontal, 20).padding(.vertical, 10)
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        }
    }

    private func action(_ title: String, _ detail: String, _ symbol: String, _ key: String?, _ run: @escaping () -> Void) -> some View {
        Button(action: run) {
            HStack(spacing: 12) {
                Image(systemName: symbol).font(.title3).foregroundStyle(Color.accentColor).frame(width: 26)
                VStack(alignment: .leading, spacing: 1) {
                    Text(title)
                    Text(detail).font(.caption).foregroundStyle(.secondary)
                }
                Spacer()
                if let key { Text("⌘" + key.uppercased()).font(.caption).foregroundStyle(.tertiary) }
            }
            .padding(.horizontal, 8).padding(.vertical, 7).contentShape(Rectangle())
        }
        .buttonStyle(RowButton())
    }
}

/// A button that is a row, and lights up under the pointer.
struct RowButton: ButtonStyle {
    @State private var over = false
    func makeBody(configuration c: Configuration) -> some View {
        c.label.background(.quaternary.opacity(c.isPressed ? 1 : over ? 0.6 : 0), in: RoundedRectangle(cornerRadius: 6)).onHover { over = $0 }
    }
}

/// The objects in the database, as a tree.
struct Sidebar: View {
    @EnvironmentObject var store: Store
    @State private var filter = ""
    @State private var closed: Set<String> = []
    @State private var opened: Set<String> = []
    @State private var dropping: Drop?
    struct Drop { var name: String, isView: Bool }

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 6) {
                Image(systemName: "magnifyingglass").foregroundStyle(.secondary).font(.caption)
                TextField("Filter", text: $filter, prompt: Text("Filter tables and columns")).textFieldStyle(.plain)
                if !filter.isEmpty {
                    Button { filter = "" } label: { Image(systemName: "xmark.circle.fill") }.buttonStyle(.plain).foregroundStyle(.secondary).accessibilityLabel("Clear the filter")
                }
            }
            .font(.callout).padding(.horizontal, 8).frame(height: 24)
            .background(.quaternary.opacity(0.5), in: RoundedRectangle(cornerRadius: 6)).padding(.horizontal, 10).padding(.vertical, 6)
            List(selection: $store.page) {
                if filter.isEmpty {
                    row(.overview)
                    row(.review, badge: store.stale.count + store.disputed.count)
                }
                let tables = store.collections.filter { c in matches(c.name) || c.fields.contains { matches($0.name) } }
                section("Tables", tables.count, add: .collection) { ForEach(tables) { table($0) } }
                let views = store.views.filter { matches($0.name) }
                if !views.isEmpty { section("Views", views.count) { ForEach(views) { view($0) } } }
                let saved = store.saved.filter { matches($0.name) }
                if !saved.isEmpty { section("Saved Queries", saved.count) { ForEach(saved) { query($0) } } }
                if filter.isEmpty {
                    section("Knowledge", add: .claim) { row(.claims); row(.decisions); row(.relations) }
                    section("Server") { row(.branches, badge: store.openBranches.count); row(.tasks); row(.health) }
                }
            }
            .scrollContentBackground(.hidden)
            .environment(\.defaultMinListRowHeight, 24)
        }
        .background(Color(nsColor: .windowBackgroundColor))
        .confirmationDialog(dropping?.isView == true ? "Delete the view \(dropping?.name ?? "")?" : "Delete the table \(dropping?.name ?? "") and all its rows?",
                            isPresented: Binding(get: { dropping != nil }, set: { if !$0 { dropping = nil } }), presenting: dropping) { d in
            Button(d.isView ? "Delete View" : "Delete Table", role: .destructive) { Task { await store.change("DROP \(d.isView ? "VIEW" : "COLLECTION") \(AQL.name(d.name))") } }
        } message: { Text($0.isView ? "The tables it reads stay as they are." : "This cannot be undone.") }
    }

    private func matches(_ name: String) -> Bool { filter.isEmpty || name.localizedCaseInsensitiveContains(filter) }

    private func icon(_ name: String, _ colour: Color = .secondary) -> some View { Image(systemName: name).font(.system(size: 12)).foregroundStyle(colour).frame(width: 18) }

    /// The tag must come last, or the row cannot be chosen.
    private func row(_ p: Page, badge: Int = 0) -> some View {
        HStack(spacing: 5) { icon(store.symbol(p)); Text(store.title(p)).lineLimit(1) }.badge(badge).tag(p)
    }

    private func section<V: View>(_ title: String, _ count: Int? = nil, add: Store.Form? = nil, @ViewBuilder _ content: () -> V) -> some View {
        Section(isExpanded: Binding(get: { !closed.contains(title) }, set: { if $0 { closed.remove(title) } else { closed.insert(title) } }), content: content) {
            HStack(spacing: 5) {
                Text(title)
                if let count { Text(count.formatted()).monospacedDigit().foregroundStyle(.tertiary) }
                Spacer()
                if let add {
                    Button { store.form = add } label: { Image(systemName: "plus").frame(width: 18, height: 16).contentShape(Rectangle()) }
                        .buttonStyle(.plain).help(add.rawValue + "…").accessibilityLabel(add.rawValue)
                }
            }
        }
    }

    private func table(_ c: Collection) -> some View {
        // A table found by one of its columns opens, to show which.
        DisclosureGroup(isExpanded: Binding(get: { opened.contains(c.name) || !matches(c.name) }, set: { if $0 { opened.insert(c.name) } else { opened.remove(c.name) } })) {
            ForEach(c.fields.filter { matches(c.name) || matches($0.name) }) { f in
                HStack(spacing: 5) {
                    icon(f.primaryKey ? "key.fill" : f.references.isEmpty ? "circle.fill" : "link", f.primaryKey ? .orange : .secondary.opacity(f.references.isEmpty ? 0.4 : 1))
                        .imageScale(f.primaryKey || !f.references.isEmpty ? .small : .small).scaleEffect(f.primaryKey || !f.references.isEmpty ? 0.8 : 0.4)
                    Text(f.name)
                    Spacer(minLength: 4)
                    Text(f.type.lowercased()).font(.caption).foregroundStyle(.tertiary)
                }
                .lineLimit(1).help(f.references.isEmpty ? "\(f.name): \(f.type)" : "\(f.name): \(f.type), refers to \(f.references)")
            }
            ForEach(c.indexes.filter { _ in matches(c.name) }) { x in
                HStack(spacing: 5) { icon("bolt").scaleEffect(0.8); Text(x.name); Spacer(minLength: 4); Text(x.fields).font(.caption).foregroundStyle(.tertiary) }
                    .lineLimit(1).help("\(x.unique ? "Unique index" : "Index") on \(x.fields)")
            }
        } label: {
            HStack(spacing: 5) {
                icon("tablecells", .accentColor)
                Text(c.name).lineLimit(1)
                Spacer(minLength: 4)
                if let n = store.counts[c.name] { Text(n.formatted(.number.notation(.compactName))).font(.caption).monospacedDigit().foregroundStyle(.tertiary).help("\(n.formatted()) rows") }
            }
            .contextMenu { tableMenu(c) }
            .tag(Page.collection(c.name))
        }
    }

    @ViewBuilder private func tableMenu(_ c: Collection) -> some View {
        let n = AQL.short(c.name), fields = c.fields.map { AQL.short($0.name) }
        Button("Open") { store.page = .collection(c.name) }
        Button("Open in New Tab") { store.page = .collection(c.name); store.keep(tab: .collection(c.name)) }
        Button("Query This Table") { store.newQuery("FIND RECORDS IN \(n) LIMIT 100;") }
        Divider()
        Button("Copy Name") { NSPasteboard.general.clearContents(); NSPasteboard.general.setString(c.name, forType: .string) }
        Menu("New Script") {
            Button("Create") { store.newQuery(c.definition) }
            Button("Find") { store.newQuery("FIND \(fields.joined(separator: ", "))\n  IN \(n)\n  WHERE \(fields[0]) = ?;") }
            Button("Insert") { store.newQuery("INSERT INTO \(n) {\n  " + fields.map { $0 + ": ?" }.joined(separator: ",\n  ") + "\n};") }
            Button("Update") { store.newQuery("UPDATE \(n)\n  SET \(fields.last ?? "") = ?\n  WHERE \(fields[0]) = ?;") }
            Button("Delete") { store.newQuery("REMOVE FROM \(n)\n  WHERE \(fields[0]) = ?;") }
        }
        Divider()
        Button("Delete Table…") { dropping = Drop(name: c.name, isView: false) }.disabled(store.branch != "main")
    }

    private func view(_ v: Shown) -> some View {
        HStack(spacing: 5) { icon("eye", .accentColor); Text(v.name).lineLimit(1) }.help(v.query)
            .contextMenu {
                Button("Open") { store.page = .view(v.name) }
                Button("Query This View") { store.newQuery("SELECT * FROM \(AQL.short(v.name)) LIMIT 100;") }
                Button("Show Definition") { store.newQuery(v.definition) }
                Divider()
                Button("Delete View…") { dropping = Drop(name: v.name, isView: true) }.disabled(store.branch != "main")
            }
            .tag(Page.view(v.name))
    }

    private func query(_ x: SavedQuery) -> some View {
        HStack(spacing: 5) { icon("terminal"); Text(x.name).lineLimit(1) }.frame(maxWidth: .infinity, alignment: .leading).contentShape(Rectangle())
            .onTapGesture { store.open(saved: x) }
            .accessibilityAddTraits(.isButton)
            .contextMenu {
                Button("Open") { store.open(saved: x) }
                Button("Rename…") { store.askToRename(x) }
                Button("Delete", role: .destructive) { store.remove(saved: x.name) }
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
                            if store.unsaved(t) { Circle().fill(.orange).frame(width: 6, height: 6).help("Not saved").accessibilityLabel("Not saved") }
                            Button { store.askToClose(t) } label: { Image(systemName: "xmark").font(.system(size: 8, weight: .bold)).frame(width: 14, height: 14).contentShape(Rectangle()) }
                                .buttonStyle(.plain).foregroundStyle(.secondary).accessibilityLabel("Close \(store.title(t))")
                        }
                        .padding(.horizontal, 10).frame(height: 30)
                        .background(on ? Color(nsColor: .textBackgroundColor) : .clear, ignoresSafeAreaEdges: [])
                        .overlay(alignment: .top) { if on { Rectangle().fill(Color.accentColor).frame(height: 2) } }
                        .overlay(alignment: .trailing) { Divider() }
                        .contentShape(Rectangle())
                        .simultaneousGesture(TapGesture(count: 2).onEnded { store.keep(tab: t) })
                        .onTapGesture { store.page = t }
                        .contextMenu {
                            if store.preview == t { Button("Keep Open") { store.keep(tab: t) } }
                            Button("Close") { store.askToClose(t) }
                            Button("Close Others") { store.closeOthers(than: t) }.disabled(store.tabs.count < 2)
                        }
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
            HStack(spacing: 5) { Circle().fill(.green).frame(width: 6, height: 6); Text(store.sharesServer ? "Connected to a running server" : "Connected") }
            Text("Branch \(store.branch)")
            Text("Acting as \(store.agent)")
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
            Text(((store.directory?.path ?? "") as NSString).abbreviatingWithTildeInPath).truncationMode(.head).textSelection(.enabled)
        }
        .font(.caption).foregroundStyle(.secondary).lineLimit(1).padding(.horizontal, 10).frame(height: 22)
        .background(.quaternary.opacity(0.35))
    }
}

struct Workspace: View {
    @EnvironmentObject var store: Store

    var body: some View {
        NavigationSplitView {
            Sidebar().navigationSplitViewColumnWidth(min: 200, ideal: 250, max: 420)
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
                Button { store.newQuery() } label: { Label("New Query", systemImage: "terminal").labelStyle(.titleAndIcon) }.help("New query (⌘T)")
                Button { Task { await store.refresh() } } label: { Label("Refresh", systemImage: "arrow.clockwise") }.help("Read everything again (⌘R)")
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
                    .help("Go to any page, claim, table or action (⌘K)")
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
        case .view(let name): if let v = store.views.first(where: { $0.name == name }) { ViewRows(view: v) }
        case .collection(let name): if let c = store.collections.first(where: { $0.name == name }) { Records(collection: c) }
        }
    }
}
