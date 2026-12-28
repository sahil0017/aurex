import SwiftUI

struct Records: View {
    var collection: Collection
    @EnvironmentObject var store: Store
    @Environment(\.tabActive) private var active
    @State private var result = ResultSet(json: [:])
    @State private var total: Int?
    @State private var typed = ""
    @State private var offset = 0
    @State private var selected = IndexSet()
    @State private var error: String?
    @State private var time = 0.0
    @State private var editing: Edit?
    @State private var deleting: Deletion?
    @State private var view = Part.data
    /// Changes not saved yet, by branch, primary key and then field. Each is saved only on
    /// the branch it was made on.
    @State private var drafts: [String: [[Value]: [String: Value]]] = [:]
    private var draft: [[Value]: [String: Value]] {
        get { drafts[store.branch] ?? [:] }
        nonmutating set { drafts[store.branch] = newValue.isEmpty ? nil : newValue }
    }
    @State private var focus: Cell?
    @State private var reviewing = false
    @State private var importing: Incoming?
    private let page = 200
    struct Incoming: Identifiable { let id = UUID(); var text: String, from: String }

    /// Which records are shown. It is kept in the store, so that others can change it.
    private var look: Look { store.looks[collection.name] ?? Look() }
    private func set(_ change: (inout Look) -> Void) {
        var l = look
        change(&l)
        offset = 0
        store.looks[collection.name] = l
    }
    private var order: (field: String, ascending: Bool)? {
        look.orderBy.flatMap { f in collection.fields.contains { $0.name == f } ? (f, look.ascending) : nil }
    }

    enum Part: String, CaseIterable { case data = "Data", structure = "Structure", definition = "DDL" }
    struct Edit: Identifiable { let id = UUID(); var row: Row? }
    struct Deletion: Identifiable { let id = UUID(); var keys: [[Value]]; var impact: String }

    var body: some View {
        VStack(spacing: 0) {
            switch view {
            case .data: data
            case .structure: Structure(collection: collection)
            case .definition: Editor(text: .constant(collection.definition), selected: .constant(""), editable: false)
            }
            Divider()
            HStack(spacing: 10) {
                Picker("View", selection: $view) { ForEach(Part.allCases, id: \.self) { Text($0.rawValue).tag($0) } }
                    .pickerStyle(.segmented).labelsHidden().fixedSize()
                if view == .definition { Button("Open in Query Tool") { store.newQuery(collection.definition) } }
                Spacer()
                if view == .data { paging }
            }
            .controlSize(.small).padding(.horizontal, 10).frame(height: 30)
        }
        .task(id: "\(active) \(store.revision) \(look.hashValue) \(offset)") { if active { await load() } }
        .onChange(of: store.openBranches.map(\.name)) { _, open in drafts = drafts.filter { open.contains($0.key) } }
        .onChange(of: drafts.isEmpty) {
            let me = Page.collection(collection.name)
            if drafts.isEmpty { store.drafts.remove(me) } else { store.drafts.insert(me); store.keep(tab: me) }
        }
        .onAppear { typed = look.condition }
        .onChange(of: look) { (offset, focus, typed) = (0, nil, look.condition) }
        .sheet(item: $editing) { RecordForm(collection: collection, row: $0.row) }
        .sheet(item: $importing) { ImportSheet(collection: collection, text: $0.text, from: $0.from) }
        .confirmationDialog(deleting?.keys.count == 1 ? "Delete record \(deleting!.keys[0].map(\.display).joined(separator: ", "))?" : "Delete \(deleting?.keys.count ?? 0) records?",
                            isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }), presenting: deleting) { d in
            Button("Delete", role: .destructive) { remove(d.keys) }
        } message: { Text("This cannot be undone. " + $0.impact) }
    }

    @ViewBuilder private var data: some View {
        HStack(spacing: 6) {
            Button { editing = Edit() } label: { Label("Add Row", systemImage: "plus") }.disabled(!mayEdit)
            Button { askToDelete() } label: { Label("Delete", systemImage: "trash") }.disabled(!mayEdit || selected.isEmpty)
            Button { if let i = selected.first, i < result.rows.count { editing = Edit(row: result.records[i]) } } label: { Label("Form", systemImage: "rectangle.and.pencil.and.ellipsis") }
                .disabled(!mayEdit || selected.count != 1).help("Edit the record in a form")
            Menu {
                Button("Import CSV…") { chooseImport() }.disabled(!mayEdit)
                Button("Export CSV…") { Task { await exportAll() } }
                Divider()
                Button("Open in Query Tool") { store.newQuery("FIND RECORDS IN \(AQL.short(collection.name))\(look.clause)\(ordering)\n  LIMIT 100;") }
            } label: { Image(systemName: "ellipsis.circle") }.menuIndicator(.hidden).fixedSize().accessibilityLabel("More")
            Divider().frame(height: 14)
            Text("WHERE").font(.caption.monospaced().weight(.semibold)).foregroundStyle(.secondary)
            TextField("Condition", text: $typed, prompt: hint(example)).textFieldStyle(.roundedBorder)
                .font(.system(size: 11.5, design: .monospaced)).autocorrectionDisabled()
                .onSubmit { set { $0.condition = typed.trimmingCharacters(in: .whitespacesAndNewlines) } }
                .onChange(of: typed) { if typed.isEmpty && !look.condition.isEmpty { set { $0.condition = "" } } }
            if !draft.isEmpty {
                let n = draft.values.reduce(0) { $0 + $1.count }
                Button("\(n) unsaved") { reviewing = true }.buttonStyle(.link).foregroundStyle(.orange).help("Show the statements that saving will run")
                    .popover(isPresented: $reviewing, arrowEdge: .bottom) {
                        Changes(statements: updates { $0.literal }, discard: { (draft, reviewing) = ([:], false) }, save: { reviewing = false; save() })
                    }
                Button("Discard") { draft = [:] }
                Button("Save") { save() }.keyboardShortcut("s").buttonStyle(.borderedProminent).help("Save all changes in one transaction (⌘S)")
            }
            let others = drafts.keys.filter { $0 != store.branch }.sorted()
            if !others.isEmpty { Text("unsaved on \(others.joined(separator: ", "))").font(.caption).foregroundStyle(.orange).lineLimit(1).help("Switch back to save or discard those changes") }
            ValueToggle()
        }
        .controlSize(.small).padding(.horizontal, 10).frame(height: 34)
        if !look.filters.isEmpty || came != nil {
            HStack(spacing: 6) {
                if let came { Button { store.followBack() } label: { Label(came.name, systemImage: "chevron.left") }.help("Back to \(came.name)") }
                ForEach(look.filters, id: \.self) { f in
                    HStack(spacing: 4) {
                        Text(f.text).font(.caption.monospaced()).lineLimit(1).truncationMode(.middle).frame(maxWidth: 260).fixedSize()
                        Button { set { $0.filters.removeAll { $0 == f } } } label: { Image(systemName: "xmark.circle.fill") }
                            .buttonStyle(.plain).foregroundStyle(.secondary).accessibilityLabel("Remove the filter \(f.text)")
                    }
                    .padding(.horizontal, 7).padding(.vertical, 2).background(Color.accentColor.opacity(0.14), in: Capsule())
                }
                if look.filters.count > 1 { Button("Clear All") { set { $0.filters = [] } }.buttonStyle(.link) }
                Spacer()
            }
            .controlSize(.small).padding(.horizontal, 10).padding(.bottom, 6)
        }
        Divider()
        if let error { Problem(text: error).padding(10); Spacer() } else {
            WithValue(columns: collection.fields.map(\.name), rows: rows, types: collection.fields.map(\.type), focus: focus,
                      onEdit: focus.map { mayEdit && !collection.fields[$0.column].primaryKey } == true ? change : nil) {
            Grid(columns: collection.fields.map(\.name), rows: rows, types: collection.fields.map(\.type), keys: Set(collection.fields.filter(\.primaryKey).map(\.name)),
                 selection: $selected, numbersFrom: offset, sortable: Set(collection.fields.map(\.name)),
                 onSort: { f, up in set { ($0.orderBy, $0.ascending) = (f, up) } },
                 editable: mayEdit ? Set(collection.fields.filter { !$0.primaryKey }.map(\.name)) : [], changed: changed, onEdit: change,
                 focus: $focus, links: Set(collection.fields.filter { !$0.references.isEmpty }.map(\.name)), onFollow: follow, actions: offers,
                 sorted: order, widths: store.widths[collection.name] ?? [:], onWidth: { store.widths[collection.name, default: [:]][$0] = $1 },
                 onPaste: mayEdit ? { importing = Incoming(text: $0, from: "the clipboard") } : nil, onInspect: { store.viewingValue.toggle() })
            }
        }
    }

    private var came: Store.Place? { store.cameFrom.last.flatMap { $0.to == collection.name ? $0 : nil } }

    // MARK: Following references and filtering

    private func follow(_ row: Int, _ column: Int) {
        let f = collection.fields[column], v = rows[row][column]
        guard v != .null, let key = store.collections.first(where: { $0.name == f.references })?.key else { return }
        store.follow(to: f.references, [.equal(key.name, v)])
    }

    /// What the menu of a cell offers besides editing.
    private func offers(_ row: Int, _ column: Int) -> [GridAction] {
        let f = collection.fields[column], v = rows[row][column], shown = v == .null ? "null" : String(v.display.prefix(30))
        var filters: [(String, Filter)] = [("Is \(shown)", .equal(f.name, v)), ("Is Not \(shown)", .different(f.name, v))]
        if v != .null {
            if f.type != "BOOL" && f.type != "UUID" {
                filters += [("At Least \(shown)", Filter(field: f.name, op: ">=", literal: v.literal)), ("At Most \(shown)", Filter(field: f.name, op: "<=", literal: v.literal))]
            }
            filters += [("Is Null", .equal(f.name, .null)), ("Is Not Null", .different(f.name, .null))]
        }
        var out = [GridAction(title: "Filter \(f.name)", children: filters.map { x in
            GridAction(title: x.0, run: { set { if !$0.filters.contains(x.1) { $0.filters.append(x.1) } } })
        })]
        if !f.references.isEmpty && v != .null { out.append(GridAction(title: "Go to \(shown) in \(f.references)", run: { follow(row, column) })) }
        let from = store.collections.flatMap { c in c.fields.filter { $0.references == collection.name }.map { (c.name, $0.name) } }
        if !from.isEmpty, let key = self.key(of: result.rows[row]).first { // which has one field, if others refer to it
            out.append(GridAction(title: "Records That Refer to \(key.display.prefix(30))", children: from.map { c, field in
                GridAction(title: "\(c) by \(field)", run: { store.follow(to: c, [.equal(field, key)]) })
            }))
        }
        out.append(GridAction(title: store.viewingValue ? "Hide Value" : "View Value", run: { focus = Cell(row: row, column: column); store.viewingValue.toggle() }))
        return out
    }

    // MARK: Import and export

    private func chooseImport() {
        let p = NSOpenPanel()
        p.allowedContentTypes = [.commaSeparatedText, .tabSeparatedText, .plainText]
        p.message = "Choose a CSV file to add to \(collection.name)."
        guard p.runModal() == .OK, let url = p.url else { return }
        do {
            let data = try Data(contentsOf: url)
            // Older spreadsheets do not write UTF-8.
            guard let text = String(data: data, encoding: .utf8) ?? String(data: data, encoding: .windowsCP1252) else { throw Failure(message: "It is not a text file.") }
            importing = Incoming(text: text, from: url.lastPathComponent)
        } catch { store.problem = "“\(url.lastPathComponent)” could not be read. \(error.localizedDescription)" }
    }

    private func exportAll() async {
        do { store.export(try await store.read("FIND RECORDS IN \(AQL.name(collection.name))\(look.clause)\(ordering)"), named: collection.name) } catch {
            store.problem = error.localizedDescription.capitalizedFirst
        }
    }

    private var paging: some View {
        HStack(spacing: 8) {
            Text(String(format: "%.1f ms", time)).foregroundStyle(.secondary)
            Text(result.rows.isEmpty ? "0 rows" : "\((offset + 1).formatted())–\((offset + result.rows.count).formatted()) of \((total ?? 0).formatted()) rows")
            Button { offset = max(0, offset - page) } label: { Image(systemName: "chevron.left") }.disabled(offset == 0).accessibilityLabel("Previous page")
            Button { offset += page } label: { Image(systemName: "chevron.right") }.disabled(offset + page >= total ?? 0).accessibilityLabel("Next page")
        }
        .font(.caption).monospacedDigit()
    }

    private var mayEdit: Bool { true } // a closed branch refuses changes itself
    /// The primary key of a record as it was read, which may have several fields.
    private func key(of r: [Value]) -> [Value] {
        collection.keys.compactMap { k in collection.fields.firstIndex { $0.name == k.name }.flatMap { $0 < r.count ? r[$0] : nil } }
    }

    /// What is saved, with the changes that are not laid over it.
    private var rows: [[Value]] {
        if draft.isEmpty { return result.rows }
        return result.rows.map { r in
            guard let d = draft[key(of: r)] else { return r }
            return zip(collection.fields, r).map { d[$0.name] ?? $1 }
        }
    }

    private var changed: Set<String> {
        var out = Set<String>()
        for (i, r) in result.rows.enumerated() {
            for name in draft[key(of: r)]?.keys ?? [:].keys { if let c = collection.fields.firstIndex(where: { $0.name == name }) { out.insert("\(i) \(c)") } }
        }
        return out
    }

    private func change(_ row: Int, _ column: Int, _ text: String?) {
        let f = collection.fields[column], saved = result.rows[row][column], key = self.key(of: result.rows[row])
        do {
            if text == nil && f.notNull { throw Failure(message: "\(f.name) must have a value.") }
            let v = try text.map(f.value(from:)) ?? .null
            draft[key, default: [:]][f.name] = v == saved ? nil : v
            if draft[key]?.isEmpty == true { draft[key] = nil }
        } catch { store.problem = error.localizedDescription }
    }

    /// One statement for each changed record, with its values written by add.
    private func updates(_ add: (Value) -> String) -> [String] {
        draft.sorted { a, b in
            for (x, y) in zip(a.key, b.key) where x != y { return (x.number ?? 0, x.display) < (y.number ?? 0, y.display) }
            return false
        }.map { key, fields in
            let set = fields.sorted { $0.key < $1.key }.map { "\(AQL.short($0)) = \(add($1))" }.joined(separator: ", ")
            return "UPDATE \(AQL.short(collection.name)) SET \(set) WHERE \(collection.isRecord(key, add))"
        }
    }

    private func save() {
        var args: [Value] = []
        let all = updates { args.append($0); return "$\(args.count)" }
        let branch = store.branch
        Task { if await store.change((["BEGIN"] + all + ["COMMIT"]).joined(separator: "; "), args) { drafts[branch] = nil } }
    }

    private var example: String {
        guard let f = collection.fields.first(where: { !$0.primaryKey }) ?? collection.fields.first else { return "" }
        return "such as " + AQL.short(f.name) + (f.type == "INT" || f.type == "FLOAT" || f.type.hasPrefix("DECIMAL") ? " > 10" : f.type == "BOOL" ? " = TRUE" : " CONTAINS \"a\"")
    }

    private var ordering: String {
        guard let o = order else { return "" }
        // The key last keeps the pages from overlapping when values are equal.
        let last = collection.keys.filter { $0.name != o.field }.map { ", " + AQL.short($0.name) }.joined()
        return " ORDER BY \(AQL.short(o.field)) \(o.ascending ? "ASC" : "DESC")\(last)"
    }

    private func load() async {
        let from = AQL.name(collection.name) + look.clause
        do {
            let r = try await store.readAll("FIND RECORDS IN \(from)\(ordering) LIMIT \(page) OFFSET \(offset); FIND COUNT(*) IN \(from)")
            guard !Task.isCancelled, r.count == 2 else { return }
            if r[0].rows != result.rows { selected = [] }
            (result, error, time) = (r[0], nil, store.lastTime)
            total = r[1].rows.first.map { Int($0[0].number ?? 0) }
            if r[0].rows.isEmpty && offset > 0 { offset = max(0, offset - page) }
        } catch {
            guard !Task.isCancelled else { return }
            (self.error, total) = (error.localizedDescription, nil)
        }
    }

    private func askToDelete() {
        let keys = selected.filter { $0 < result.rows.count }.map { key(of: result.rows[$0]) }
        guard !keys.isEmpty else { return }
        Task {
            // What rests on each is worth knowing, but not for hundreds.
            let r = try? await store.readAll(keys.prefix(50).map { "IMPACT \(AQL.name(collection.name))(\($0.map(\.literal).joined(separator: ", ")))" }.joined(separator: "; "))
            let claims = Set((r ?? []).flatMap { $0.records.map { Claim($0).id } })
            deleting = Deletion(keys: keys, impact: claims.isEmpty ? "No knowledge rests on \(keys.count == 1 ? "it" : "them")."
                : "\(claims.count == 1 ? "1 claim or decision rests" : "\(claims.count) claims and decisions rest") on \(keys.count == 1 ? "it" : "them") and will become stale.")
        }
    }

    private func remove(_ keys: [[Value]]) {
        var args: [Value] = []
        let all = keys.map { k in "REMOVE FROM \(AQL.name(collection.name)) WHERE \(collection.isRecord(k) { args.append($0); return "$\(args.count)" })" }.joined(separator: "; ")
        Task { if await store.change("BEGIN; \(all); COMMIT", args) { for k in keys { draft[k] = nil } } }
    }
}

/// What saving edits will do, before it is done.
struct Changes: View {
    var statements: [String]
    var discard: () -> Void
    var save: () -> Void
    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Saving will run \(statements.count == 1 ? "this statement" : "these \(statements.count) statements in one transaction")").font(.callout.weight(.semibold))
            Editor(text: .constant(statements.joined(separator: ";\n") + ";"), selected: .constant(""), editable: false)
                .frame(width: 560, height: 200).border(.separator)
            HStack {
                Spacer()
                Button("Discard All", action: discard)
                Button("Save", action: save).buttonStyle(.borderedProminent)
            }
        }
        .padding(14)
    }
}

struct RecordForm: View {
    var collection: Collection
    var row: Row?
    @EnvironmentObject var store: Store
    @State private var text: [String: String]
    @State private var given: Set<String>

    init(collection: Collection, row: Row?) {
        self.collection = collection
        self.row = row
        var t: [String: String] = [:], g = Set<String>()
        for f in collection.fields {
            let v = row?[f.name] ?? .null
            t[f.name] = v == .null && f.type == "BOOL" ? "false" : v.display
            if v != .null || f.notNull || f.primaryKey { g.insert(f.name) }
        }
        _text = State(initialValue: t)
        _given = State(initialValue: g)
    }

    var body: some View {
        Sheet(title: row == nil ? "Add to \(collection.name)" : "Edit \(collection.keys.map { row![$0.name].display }.joined(separator: ", "))",
              action: row == nil ? "Add" : "Save", width: 520, save: save) {
            ForEach(collection.fields) { f in
                let required = f.notNull || f.primaryKey
                HStack {
                    if f.type == "BOOL" {
                        Toggle(f.name, isOn: Binding(get: { text[f.name] == "true" }, set: { text[f.name] = $0 ? "true" : "false" })).disabled(!given.contains(f.name))
                    } else {
                        TextField(f.name, text: Binding(get: { text[f.name] ?? "" }, set: {
                            text[f.name] = $0
                            if !required && !$0.isEmpty { given.insert(f.name) }
                        }), prompt: hint(given.contains(f.name) ? prompt(f) : "no value"), axis: f.type == "TEXT" ? .vertical : .horizontal)
                        .disabled(f.primaryKey && row != nil)
                    }
                    if !required {
                        Toggle("Has a value", isOn: Binding(get: { given.contains(f.name) }, set: {
                            if $0 { given.insert(f.name) } else { given.remove(f.name); if f.type != "BOOL" { text[f.name] = "" } }
                        }))
                        .labelsHidden().toggleStyle(.checkbox).help("Whether it has a value")
                    }
                }
            }
        }
    }

    private func prompt(_ f: Field) -> String {
        if !f.references.isEmpty { return "\(f.type), a key in \(f.references)" }
        return f.type == "TIMESTAMP" ? "such as 2026-01-31T09:00:00Z" : f.type
    }

    private func save() async throws -> Bool {
        var values: [(Field, Value)] = []
        for f in collection.fields where !(f.primaryKey && row != nil) {
            values.append((f, given.contains(f.name) ? try f.value(from: text[f.name] ?? "") : .null))
        }
        if let row {
            // Only what changed, so as not to undo what an agent did meanwhile.
            let changed = values.filter { $1.display != row[$0.name].display || ($1 == .null) != (row[$0.name] == .null) }
            if changed.isEmpty { return true }
            let set = changed.enumerated().map { "\(AQL.name($1.0.name)) = $\($0 + 1)" }.joined(separator: ", ")
            var args = changed.map(\.1)
            let one = collection.isRecord(collection.keys.map { row[$0.name] }) { args.append($0); return "$\(args.count)" }
            return await store.change("UPDATE \(AQL.name(collection.name)) SET \(set) WHERE \(one)", args)
        }
        let fields = values.enumerated().map { "\(AQL.name($1.0.name)): $\($0 + 1)" }.joined(separator: ", ")
        return await store.change("INSERT INTO \(AQL.name(collection.name)) { \(fields) }", values.map(\.1))
    }
}

struct Structure: View {
    var collection: Collection
    @EnvironmentObject var store: Store
    @State private var indexing = false
    @State private var selected = IndexSet()

    var body: some View {
        VSplitView {
            section("Fields", least: 190) {} content: {
                Grid(columns: ["name", "type", "key", "nullable", "references", "on removal"], rows: collection.fields.map { f in
                    [.text(f.name), .text(f.type), .text(f.primaryKey ? "primary" : f.references.isEmpty ? "" : "foreign"), .bool(!f.notNull && !f.primaryKey),
                     .text(f.references), .text(f.references.isEmpty ? "" : (f.onRemove.isEmpty ? "REFUSE" : f.onRemove).lowercased())]
                }, onOpen: { i in if !collection.fields[i].references.isEmpty { store.page = .collection(collection.fields[i].references) } })
            }
            section("Indexes") {
                Button("Add Index…") { indexing = true }
                Button("Remove") {
                    let names = selected.filter { $0 < collection.indexes.count }.map { collection.indexes[$0].name }
                    Task { await store.change(names.map { "DROP INDEX \(AQL.name($0)) ON \(AQL.name(collection.name))" }.joined(separator: "; ")) }
                }
                .disabled(selected.isEmpty)
            } content: {
                Grid(columns: ["name", "fields", "unique"], rows: collection.indexes.map { [.text($0.name), .text($0.fields), .bool($0.unique)] }, selection: $selected)
            }
            section("Referenced by") {} content: {
                let from = store.collections.flatMap { c in c.fields.filter { $0.references == collection.name }.map { (c.name, $0) } }
                Grid(columns: ["collection", "field", "on removal"], rows: from.map { [.text($0.0), .text($0.1.name), .text(($0.1.onRemove.isEmpty ? "REFUSE" : $0.1.onRemove).lowercased())] },
                     onOpen: { store.page = .collection(from[$0].0) })
            }
        }
        .sheet(isPresented: $indexing) { NewIndex(collection: collection) }
    }

    private func section<A: View, V: View>(_ title: String, least: CGFloat = 90, @ViewBuilder _ actions: () -> A, @ViewBuilder content: () -> V) -> some View {
        VStack(spacing: 0) {
            HStack { Text(title).font(.callout.weight(.semibold)); Spacer(); actions().disabled(store.branch != "main") }
                .controlSize(.small).padding(.horizontal, 10).frame(height: 28).background(.quaternary.opacity(0.35))
            Divider()
            content()
        }
        .frame(minHeight: least)
    }
}

struct NewIndex: View {
    var collection: Collection
    @EnvironmentObject var store: Store
    @State private var name = ""
    @State private var fields: [String] = []
    @State private var unique = false

    var body: some View {
        Sheet(title: "Add Index", action: "Add", ready: !name.isEmpty && !fields.isEmpty) {
            await store.change("CREATE \(unique ? "UNIQUE " : "")INDEX \(AQL.name(name)) ON \(AQL.name(collection.name)) (\(fields.map(AQL.name).joined(separator: ", ")))")
        } content: {
            TextField("Name", text: $name, prompt: hint("such as by_name"))
            Section {
                ForEach(collection.fields) { f in
                    Toggle(isOn: Binding(get: { fields.contains(f.name) }, set: { on in
                        if on { fields.append(f.name) } else { fields.removeAll { $0 == f.name } }
                    })) { Text(f.name) + Text(fields.firstIndex(of: f.name).map { "  \($0 + 1)" } ?? "").foregroundStyle(.secondary) }
                }
            } header: { Text("Fields, in the order chosen") }
            Toggle("No two records may have the same values", isOn: $unique)
        }
    }
}

struct NewCollection: View {
    @EnvironmentObject var store: Store
    @State private var name = ""
    @State private var fields = [Draft(name: "id", type: "INT")]
    @State private var key = 0

    struct Draft: Identifiable { let id = UUID(); var name = "", type = "TEXT", required = false, references = "" }

    var body: some View {
        Sheet(title: "New Collection", action: "Create", ready: !name.isEmpty && fields.allSatisfy { !$0.name.isEmpty }, width: 620, save: save) {
            TextField("Name", text: $name, prompt: hint("such as customers"))
            Section {
                ForEach($fields) { $f in
                    HStack {
                        TextField("Field", text: $f.name, prompt: hint("such as name")).labelsHidden()
                        Picker("Refers to", selection: $f.references) {
                            Text("Value").tag("")
                            ForEach(store.collections) { Text("Key in \($0.name)").tag($0.name) }
                        }
                        .labelsHidden().frame(width: 130)
                        Picker("Type", selection: $f.type) {
                            ForEach(["TEXT", "INT", "FLOAT", "BOOL", "TIMESTAMP", "UUID", "DECIMAL(12,2)"], id: \.self) { Text($0).tag($0) }
                        }
                        .labelsHidden().frame(width: 112).disabled(!f.references.isEmpty)
                        if f.id == fields.first?.id {
                            Text("Key").font(.caption).foregroundStyle(.secondary).frame(width: 74)
                        } else {
                            Toggle("Required", isOn: $f.required).toggleStyle(.checkbox).labelsHidden().help("Required")
                            Text("Required").font(.caption)
                            Button { fields.removeAll { $0.id == f.id } } label: { Image(systemName: "minus.circle") }.buttonStyle(.plain).accessibilityLabel("Remove field")
                        }
                    }
                }
                Button("Add Field") { fields.append(Draft()) }
            } header: { Text("Fields") } footer: { Text("The first field is the primary key: TEXT, INT, TIMESTAMP or UUID.").font(.caption).foregroundStyle(.secondary) }
        }
    }

    private func save() async throws -> Bool {
        let made = fields.enumerated().map { i, f in
            var s = "\(AQL.name(f.name)): "
            // A reference has the type of the key it holds.
            s += store.collections.first { $0.name == f.references }?.key?.type ?? f.type
            if i == 0 { s += " PRIMARY KEY" } else if f.required { s += " NOT NULL" }
            if !f.references.isEmpty { s += " REFERENCES \(AQL.name(f.references))" }
            return s
        }
        let ok = await store.change("CREATE COLLECTION \(AQL.name(name)) WITH SCHEMA { \(made.joined(separator: ", ")) }")
        if ok { store.page = .collection(name) }
        return ok
    }
}
