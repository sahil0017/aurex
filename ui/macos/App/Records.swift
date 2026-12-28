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
    /// Changes not saved yet, by branch. Each is saved only on the branch it was made on.
    @State private var drafts: [String: Pending] = [:]
    private var draft: Pending {
        get { drafts[store.branch] ?? Pending() }
        nonmutating set { drafts[store.branch] = newValue.isEmpty ? nil : newValue }
    }
    /// A cell of a new row, to type into at once.
    @State private var begin: Cell?
    /// What the filter being written is about. Empty for a condition in AQL.
    @State private var asked: String?
    @State private var op = ""
    @State private var focus: Cell?
    @State private var reviewing = false
    @State private var importing: Incoming?
    @AppStorage("pageSize") private var page = 200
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
    struct Deletion: Identifiable { let id = UUID(); var impact: String }

    var body: some View {
        VStack(spacing: 0) {
            toolbar
            Divider()
            switch view {
            case .data: data
            case .structure: Structure(collection: collection)
            case .definition: Editor(text: .constant(collection.definition), selected: .constant(""), editable: false)
            }
        }
        .task(id: "\(active) \(store.revision) \(look.hashValue) \(offset) \(page)") { if active { await load() } }
        .onChange(of: store.openBranches.map(\.name)) { _, open in drafts = drafts.filter { open.contains($0.key) } }
        .onChange(of: drafts.isEmpty) {
            let me = Page.collection(collection.name)
            if drafts.isEmpty { store.drafts.remove(me) } else { store.drafts.insert(me); store.keep(tab: me) }
        }
        .onChange(of: look) { (offset, focus) = (0, nil) }
        .onChange(of: page) { offset = 0 }
        .sheet(item: $editing) { RecordForm(collection: collection, row: $0.row) }
        .sheet(item: $importing) { ImportSheet(collection: collection, text: $0.text, from: $0.from) }
        .confirmationDialog("Save, and delete \(draft.removed.count == 1 ? "1 row" : "\(draft.removed.count) rows")?",
                            isPresented: Binding(get: { deleting != nil }, set: { if !$0 { deleting = nil } }), presenting: deleting) { _ in
            Button("Save and Delete", role: .destructive) { save() }
        } message: { Text("This cannot be undone. " + $0.impact) }
    }

    private var toolbar: some View {
        HStack(spacing: 6) {
            Picker("View", selection: $view) { ForEach(Part.allCases, id: \.self) { Text($0.rawValue).tag($0) } }
                .pickerStyle(.segmented).labelsHidden().fixedSize()
            switch view {
            case .data:
                Divider().frame(height: 14).padding(.horizontal, 2)
                Button { addRow() } label: { Label("Add Row", systemImage: "plus") }.keyboardShortcut("i").help("Add a row, and save it with the other changes (⌘I)")
                Button { remove() } label: { Label(undeletes ? "Undelete" : "Delete", systemImage: undeletes ? "arrow.uturn.backward" : "minus") }
                    .disabled(selected.isEmpty).help("Mark the selected rows to be deleted when you save (⌫)")
                Menu {
                    Button("Add with a Form…") { editing = Edit() }
                    Button("Edit in a Form…") { if let i = selected.first { editing = Edit(row: result.records[i]) } }
                        .disabled(selected.count != 1 || selected.first! >= result.rows.count)
                    Divider()
                    Button("Import CSV…") { chooseImport() }
                    Button("Export CSV…") { Task { await exportAll() } }
                    Button("Export JSON…") { Task { await exportAll(json: true) } }
                    Divider()
                    Button("Open in Query Editor") { store.newQuery("FIND RECORDS IN \(AQL.short(collection.name))\(look.clause)\(ordering)\n  LIMIT 100;") }
                } label: { Image(systemName: "ellipsis.circle") }.menuIndicator(.hidden).fixedSize().accessibilityLabel("More")
                Spacer()
                let others = drafts.keys.filter { $0 != store.branch }.sorted()
                if !others.isEmpty { Text("unsaved on \(others.joined(separator: ", "))").font(.caption).foregroundStyle(.orange).lineLimit(1).help("Switch back to save or discard those changes") }
                if !draft.isEmpty {
                    Button { reviewing = true } label: { Text("Review").underline() }.buttonStyle(.plain).foregroundStyle(.secondary).help("Show the statements that saving will run")
                        .popover(isPresented: $reviewing, arrowEdge: .bottom) {
                            Changes(statements: draft.statements(collection) { $0.literal }, discard: { (draft, reviewing) = (Pending(), false) }, save: { reviewing = false; askToSave() })
                        }
                    Button("Discard") { draft = Pending() }
                    Button("Save \(draft.count) \(draft.count == 1 ? "Change" : "Changes")") { askToSave() }.keyboardShortcut("s").buttonStyle(.borderedProminent)
                        .help("Save all changes in one transaction (⌘S)")
                }
                ValueToggle()
            case .structure: Spacer()
            case .definition:
                Spacer()
                Button("Open in Query Editor") { store.newQuery(collection.definition) }
            }
        }
        .controlSize(.small).padding(.horizontal, 10).frame(height: 36)
    }

    /// The column the filter being written is about, or nil for a condition in AQL.
    private var asks: Field? {
        if asked == "" { return nil }
        return collection.fields.first { $0.name == asked } ?? collection.fields.first { $0.type == "TEXT" } ?? collection.fields.first
    }

    private var filterBar: some View {
        let ops = asks.map { Filter.choices($0.type) } ?? [], chosen = ops.first { $0.op == op }?.op ?? ops.first?.op ?? ""
        return HStack(spacing: 6) {
            Image(systemName: "line.3.horizontal.decrease").foregroundStyle(.secondary).accessibilityHidden(true)
            Picker("Column", selection: Binding(get: { asks?.name ?? "" }, set: { (asked, typed) = ($0, $0.isEmpty ? look.condition : "") })) {
                ForEach(collection.fields) { Text($0.name).tag($0.name) }
                Divider()
                Text("AQL condition").tag("")
            }
            .labelsHidden().fixedSize()
            if !ops.isEmpty {
                Picker("Comparison", selection: Binding(get: { chosen }, set: { op = $0 })) { ForEach(ops, id: \.op) { Text($0.name).tag($0.op) } }.labelsHidden().fixedSize()
            }
            TextField("Value", text: $typed, prompt: hint(asks == nil ? example : "Value")).textFieldStyle(.roundedBorder)
                .font(.system(size: 12, design: asks == nil ? .monospaced : .default)).autocorrectionDisabled()
                .disabled(chosen.contains("NULL")).onSubmit { apply(chosen) }
            Button("Filter") { apply(chosen) }.disabled(typed.isEmpty && !chosen.contains("NULL"))
        }
        .controlSize(.small).padding(.horizontal, 10).frame(height: 32).background(.quaternary.opacity(0.25))
    }

    private func apply(_ op: String) {
        guard let f = asks else { set { $0.condition = typed.trimmingCharacters(in: .whitespacesAndNewlines) }; return }
        do {
            let null = op.contains("NULL")
            guard null || !typed.isEmpty else { return }
            let x = Filter(field: f.name, op: op, literal: null ? "" : try f.value(from: typed).literal)
            set { if !$0.filters.contains(x) { $0.filters.append(x) } }
            typed = ""
        } catch { store.problem = error.localizedDescription }
    }

    private func chip(_ text: String, remove: @escaping () -> Void) -> some View {
        HStack(spacing: 4) {
            Text(text).font(.caption.monospaced()).lineLimit(1).truncationMode(.middle).frame(maxWidth: 260).fixedSize()
            Button(action: remove) { Image(systemName: "xmark.circle.fill") }
                .buttonStyle(.plain).foregroundStyle(.secondary).accessibilityLabel("Remove the filter \(text)")
        }
        .padding(.horizontal, 7).padding(.vertical, 2).background(Color.accentColor.opacity(0.14), in: Capsule())
    }

    @ViewBuilder private var data: some View {
        filterBar
        if !look.filters.isEmpty || !look.condition.isEmpty || came != nil {
            HStack(spacing: 6) {
                if let came { Button { store.followBack() } label: { Label(came.name, systemImage: "chevron.left") }.help("Back to \(came.name)") }
                ForEach(look.filters, id: \.self) { f in chip(f.text) { set { $0.filters.removeAll { $0 == f } } } }
                if !look.condition.isEmpty { chip(look.condition) { set { $0.condition = "" } } }
                if look.filters.count + (look.condition.isEmpty ? 0 : 1) > 1 { Button("Clear All") { set { ($0.filters, $0.condition) = ([], "") } }.buttonStyle(.link) }
                Spacer()
            }
            .controlSize(.small).padding(.horizontal, 10).frame(height: 28).background(.quaternary.opacity(0.25))
        }
        Divider()
        if let error { Problem(text: error).padding(10); Spacer() } else {
            let new = result.rows.count..<rows.count
            WithValue(columns: collection.fields.map(\.name), rows: rows, types: collection.fields.map(\.type), focus: focus,
                      onEdit: focus.map { new.contains($0.row) || !collection.fields[$0.column].primaryKey && !marked.contains($0.row) } == true ? change : nil) {
            Grid(columns: collection.fields.map(\.name), rows: rows, types: collection.fields.map(\.type), keys: Set(collection.fields.filter(\.primaryKey).map(\.name)),
                 selection: $selected, numbersFrom: offset, sortable: Set(collection.fields.map(\.name)),
                 onSort: { f, up in set { ($0.orderBy, $0.ascending) = (f, up) } },
                 editable: Set(collection.fields.filter { !$0.primaryKey }.map(\.name)), changed: changed, added: Set(new), removed: marked,
                 ids: result.rows.map(key(of:)) + draft.added.map { [.text($0.id.uuidString)] }, begin: $begin, onDelete: remove, onEdit: change,
                 focus: $focus, links: Set(collection.fields.filter { !$0.references.isEmpty }.map(\.name)), onFollow: follow, actions: offers,
                 sorted: order, widths: store.widths[collection.name] ?? [:], onWidth: { store.widths[collection.name, default: [:]][$0] = $1 },
                 onPaste: { importing = Incoming(text: $0, from: "the clipboard") }, onInspect: { store.viewingValue.toggle() })
                .overlay {
                    if rows.isEmpty, let total {
                        VStack(spacing: 8) {
                            Text(total == 0 && look.clause.isEmpty ? "This table has no rows yet" : "No rows match the filters").foregroundStyle(.secondary)
                            if look.clause.isEmpty { Button("Add Row") { addRow() } } else { Button("Clear Filters") { set { ($0.filters, $0.condition) = ([], "") } } }
                        }
                    }
                }
            }
        }
        Divider()
        Pager(offset: $offset, page: $page, shown: result.rows.count, total: total, time: time)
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
        guard row < result.rows.count else { return [] }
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
            out.append(GridAction(title: "Rows That Refer to \(key.display.prefix(30))", children: from.map { c, field in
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

    private func exportAll(json: Bool = false) async {
        do { store.export(try await store.read("FIND RECORDS IN \(AQL.name(collection.name))\(look.clause)\(ordering)"), named: collection.name, json: json) } catch {
            store.problem = error.localizedDescription.capitalizedFirst
        }
    }

    /// The primary key of a record as it was read, which may have several fields.
    private func key(of r: [Value]) -> [Value] {
        collection.keys.compactMap { k in collection.fields.firstIndex { $0.name == k.name }.flatMap { $0 < r.count ? r[$0] : nil } }
    }

    /// What is saved, with the changes that are not laid over it, and then the new rows.
    private var rows: [[Value]] {
        let d = draft
        if d.isEmpty { return result.rows }
        return result.rows.map { r in
            guard let e = d.edits[key(of: r)] else { return r }
            return zip(collection.fields, r).map { e[$0.name] ?? $1 }
        } + d.added.map { n in collection.fields.map { n.values[$0.name] ?? .null } }
    }

    private var changed: Set<String> {
        var out = Set<String>()
        for (i, r) in result.rows.enumerated() {
            for name in draft.edits[key(of: r)]?.keys ?? [:].keys { if let c = collection.fields.firstIndex(where: { $0.name == name }) { out.insert("\(i) \(c)") } }
        }
        return out
    }

    /// Rows that saving will delete.
    private var marked: Set<Int> {
        draft.removed.isEmpty ? [] : Set(result.rows.indices.filter { draft.removed.contains(key(of: result.rows[$0])) })
    }

    private func change(_ row: Int, _ column: Int, _ text: String?) {
        let f = collection.fields[column], new = row - result.rows.count
        do {
            if new >= 0 {
                guard new < draft.added.count else { return }
                // Left empty, it gets its default.
                draft.added[new].values[f.name] = try text.flatMap { $0.isEmpty ? nil : try f.value(from: $0) }
                return
            }
            let saved = result.rows[row][column], key = self.key(of: result.rows[row])
            if text == nil && f.notNull { throw Failure(message: "\(f.name) must have a value.") }
            let v = try text.map(f.value(from:)) ?? .null
            var d = draft
            d.edits[key, default: [:]][f.name] = v == saved ? nil : v
            if d.edits[key]?.isEmpty == true { d.edits[key] = nil }
            draft = d
        } catch { store.problem = error.localizedDescription }
    }

    private func addRow() {
        draft.added.append(Pending.New())
        let at = result.rows.count + draft.added.count - 1
        (selected, focus, begin) = ([at], Cell(row: at, column: 0), Cell(row: at, column: 0))
    }

    /// Whether every selected row is already marked, so that the button takes that back.
    private var undeletes: Bool { !selected.isEmpty && selected.allSatisfy(marked.contains) }

    /// Marks the selected rows. New ones just go.
    private func remove() {
        var d = draft
        let keys = selected.filter { $0 < result.rows.count }.map { key(of: result.rows[$0]) }
        if undeletes { d.removed.subtract(keys) } else { d.removed.formUnion(keys) }
        for i in selected.reversed() where i >= result.rows.count && i - result.rows.count < d.added.count { d.added.remove(at: i - result.rows.count) }
        if selected.contains(where: { $0 >= result.rows.count }) { (selected, focus) = ([], nil) }
        draft = d
    }

    /// Asks first if rows will be deleted, saying whether any knowledge rests on them.
    private func askToSave() {
        let keys = Array(draft.removed)
        guard !keys.isEmpty else { save(); return }
        Task {
            // What rests on each is worth knowing, but not for hundreds.
            let r = try? await store.readAll(keys.prefix(50).map { "IMPACT \(AQL.name(collection.name))(\($0.map(\.literal).joined(separator: ", ")))" }.joined(separator: "; "))
            let claims = Set((r ?? []).flatMap { $0.records.map { Claim($0).id } })
            deleting = Deletion(impact: claims.isEmpty ? "No knowledge rests on \(keys.count == 1 ? "it" : "them")."
                : "\(claims.count == 1 ? "1 claim or decision rests" : "\(claims.count) claims and decisions rest") on \(keys.count == 1 ? "it" : "them") and will become stale.")
        }
    }

    private func save() {
        var args: [Value] = []
        let all = draft.statements(collection) { args.append($0); return "$\(args.count)" }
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
}

/// Which rows are shown, and the way to the others.
struct Pager: View {
    @Binding var offset: Int
    @Binding var page: Int
    var shown: Int
    var total: Int?
    var time: Double

    var body: some View {
        let last = max(0, ((total ?? 0) - 1) / page * page)
        HStack(spacing: 8) {
            Text(total == nil ? "Loading…" : shown == 0 ? "0 rows" : "\((offset + 1).formatted())–\((offset + shown).formatted()) of \((total ?? 0).formatted()) rows")
            Text(String(format: "%.1f ms", time)).foregroundStyle(.secondary)
            Spacer()
            Picker("Rows on a page", selection: $page) { ForEach([50, 100, 200, 500, 1000], id: \.self) { Text("\($0) a page").tag($0) } }.labelsHidden().fixedSize()
            step("chevron.left.to.line", "First page", 0, offset > 0)
            step("chevron.left", "Previous page", max(0, offset - page), offset > 0)
            step("chevron.right", "Next page", offset + page, offset + page < total ?? 0)
            step("chevron.right.to.line", "Last page", last, offset < last)
        }
        .font(.caption).monospacedDigit().controlSize(.small).padding(.horizontal, 10).frame(height: 28)
    }

    private func step(_ symbol: String, _ name: String, _ to: Int, _ on: Bool) -> some View {
        Button { offset = to } label: { Image(systemName: symbol) }.buttonStyle(.borderless).disabled(!on).help(name).accessibilityLabel(name)
    }
}

/// The rows of a view, which are only read.
struct ViewRows: View {
    var view: Shown
    @EnvironmentObject var store: Store
    @Environment(\.tabActive) private var active
    @AppStorage("pageSize") private var page = 200
    @State private var result = ResultSet(json: [:])
    @State private var total: Int?
    @State private var offset = 0
    @State private var time = 0.0
    @State private var error: String?
    @State private var focus: Cell?
    @State private var definition = false
    /// The column it is sorted by. AQL sorts the columns of a view by their place.
    @State private var order: (column: Int, ascending: Bool)?

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 6) {
                Picker("View", selection: $definition) { Text("Data").tag(false); Text("DDL").tag(true) }.pickerStyle(.segmented).labelsHidden().fixedSize()
                Text("Read only").font(.caption).foregroundStyle(.secondary)
                Spacer()
                Menu("Export") {
                    Button("CSV…") { Task { await export(json: false) } }
                    Button("JSON…") { Task { await export(json: true) } }
                }
                .fixedSize()
                Button("Open in Query Editor") { store.newQuery(definition ? view.definition : "SELECT * FROM \(AQL.short(view.name)) LIMIT 100;") }
                if !definition { ValueToggle() }
            }
            .controlSize(.small).padding(.horizontal, 10).frame(height: 36)
            Divider()
            if definition { Editor(text: .constant(view.definition), selected: .constant(""), editable: false) } else {
                if let error { Problem(text: error).padding(10); Spacer() } else {
                    WithValue(columns: result.columns, rows: result.rows, focus: focus) {
                        Grid(columns: result.columns, rows: result.rows, numbersFrom: offset, sortable: Set(result.columns),
                             onSort: { name, up in order = result.columns.firstIndex(of: name).map { ($0, up) }; offset = 0 }, focus: $focus,
                             sorted: order.flatMap { o in o.column < result.columns.count ? (result.columns[o.column], o.ascending) : nil }, onInspect: { store.viewingValue.toggle() })
                    }
                }
                Divider()
                Pager(offset: $offset, page: $page, shown: result.rows.count, total: total, time: time)
            }
        }
        .task(id: "\(active) \(store.revision) \(offset) \(page) \(order.map { "\($0)" } ?? "") \(view.query)") { if active { await load() } }
    }

    private var select: String { "SELECT * FROM \(AQL.name(view.name))" + (order.map { " ORDER BY \($0.column + 1) \($0.ascending ? "ASC" : "DESC")" } ?? "") }

    private func load() async {
        do {
            let r = try await store.readAll("\(select) LIMIT \(page) OFFSET \(offset); SELECT COUNT(*) FROM \(AQL.name(view.name))")
            guard !Task.isCancelled, r.count == 2 else { return }
            (result, error, time, total) = (r[0], nil, store.lastTime, r[1].rows.first.map { Int($0[0].number ?? 0) })
        } catch { if !Task.isCancelled { self.error = error.localizedDescription } }
    }

    private func export(json: Bool) async {
        do { store.export(try await store.read(select), named: view.name, json: json) } catch { store.problem = error.localizedDescription.capitalizedFirst }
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
    @State private var chosen = IndexSet()
    @State private var adding = false
    @State private var dropping: String?

    var body: some View {
        VSplitView {
            section("Columns", least: 190) {
                Button("Add Column…") { adding = true }
                Button("Remove…") { dropping = chosen.first.map { collection.fields[$0].name } }.disabled(chosen.count != 1 || collection.fields[chosen.first!].primaryKey)
            } content: {
                Grid(columns: ["name", "type", "key", "nullable", "references", "on removal"], rows: collection.fields.map { f in
                    [.text(f.name), .text(f.type), .text(f.primaryKey ? "primary" : f.references.isEmpty ? "" : "foreign"), .bool(!f.notNull && !f.primaryKey),
                     .text(f.references), .text(f.references.isEmpty ? "" : (f.onRemove.isEmpty ? "REFUSE" : f.onRemove).lowercased())]
                }, selection: $chosen, onOpen: { i in if !collection.fields[i].references.isEmpty { store.page = .collection(collection.fields[i].references) } })
            }
            section("Indexes") {
                Button("Add Index…") { indexing = true }
                Button("Remove") {
                    let names = selected.filter { $0 < collection.indexes.count }.map { collection.indexes[$0].name }
                    Task { await store.change(names.map { "DROP INDEX \(AQL.name($0)) ON \(AQL.name(collection.name))" }.joined(separator: "; ")) }
                }
                .disabled(selected.isEmpty)
            } content: {
                Grid(columns: ["name", "columns", "unique"], rows: collection.indexes.map { [.text($0.name), .text($0.fields), .bool($0.unique)] }, selection: $selected)
            }
            section("Referenced by") {} content: {
                let from = store.collections.flatMap { c in c.fields.filter { $0.references == collection.name }.map { (c.name, $0) } }
                Grid(columns: ["table", "column", "on removal"], rows: from.map { [.text($0.0), .text($0.1.name), .text(($0.1.onRemove.isEmpty ? "REFUSE" : $0.1.onRemove).lowercased())] },
                     onOpen: { store.page = .collection(from[$0].0) })
            }
        }
        .sheet(isPresented: $indexing) { NewIndex(collection: collection) }
        .sheet(isPresented: $adding) { NewColumn(collection: collection) }
        .confirmationDialog("Remove the column \(dropping ?? "")?", isPresented: Binding(get: { dropping != nil }, set: { if !$0 { dropping = nil } }), presenting: dropping) { n in
            Button("Remove Column", role: .destructive) { Task { chosen = []; await store.change("ALTER COLLECTION \(AQL.name(collection.name)) DROP FIELD \(AQL.name(n))") } }
        } message: { _ in Text("Its value in every row is deleted. This cannot be undone.") }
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
            } header: { Text("Columns, in the order chosen") }
            Toggle("No two rows may have the same values", isOn: $unique)
        }
    }
}

struct NewColumn: View {
    var collection: Collection
    @EnvironmentObject var store: Store
    @State private var name = ""
    @State private var type = "TEXT"
    @State private var required = false
    @State private var fill = ""

    var body: some View {
        Sheet(title: "Add Column", action: "Add", ready: !name.isEmpty && (!required || !fill.isEmpty)) {
            var f = Field(parsing: "x: \(type)")
            f.name = name
            let value = fill.isEmpty ? "" : " FILL " + (try f.value(from: fill).literal)
            return await store.change("ALTER COLLECTION \(AQL.name(collection.name)) ADD FIELD \(AQL.name(name)): \(type)\(required ? " NOT NULL" : "")\(value)")
        } content: {
            TextField("Name", text: $name, prompt: hint("such as email"))
            Picker("Type", selection: $type) { ForEach(NewCollection.types, id: \.self) { Text($0).tag($0) } }
            Toggle("Every row must have a value", isOn: $required)
            TextField("Value for rows that exist", text: $fill, prompt: hint(required ? "required" : "none"))
        }
    }
}

struct NewCollection: View {
    static let types = ["TEXT", "INT", "FLOAT", "BOOL", "TIMESTAMP", "UUID", "DECIMAL(12,2)"]
    @EnvironmentObject var store: Store
    @State private var name = ""
    @State private var fields = [Draft(name: "id", type: "INT")]
    @State private var key = 0

    struct Draft: Identifiable { let id = UUID(); var name = "", type = "TEXT", required = false, references = "" }

    var body: some View {
        Sheet(title: "New Table", action: "Create", ready: !name.isEmpty && fields.allSatisfy { !$0.name.isEmpty }, width: 620, save: save) {
            TextField("Name", text: $name, prompt: hint("such as customers"))
            Section {
                ForEach($fields) { $f in
                    HStack {
                        TextField("Column", text: $f.name, prompt: hint("such as name")).labelsHidden()
                        Picker("Refers to", selection: $f.references) {
                            Text("Value").tag("")
                            ForEach(store.collections) { Text("Key in \($0.name)").tag($0.name) }
                        }
                        .labelsHidden().frame(width: 130)
                        Picker("Type", selection: $f.type) {
                            ForEach(Self.types, id: \.self) { Text($0).tag($0) }
                        }
                        .labelsHidden().frame(width: 112).disabled(!f.references.isEmpty)
                        if f.id == fields.first?.id {
                            Text("Key").font(.caption).foregroundStyle(.secondary).frame(width: 74)
                        } else {
                            Toggle("Required", isOn: $f.required).toggleStyle(.checkbox).labelsHidden().help("Required")
                            Text("Required").font(.caption)
                            Button { fields.removeAll { $0.id == f.id } } label: { Image(systemName: "minus.circle") }.buttonStyle(.plain).accessibilityLabel("Remove column")
                        }
                    }
                }
                Button("Add Column") { fields.append(Draft()) }
            } header: { Text("Columns") } footer: { Text("The first column is the primary key: TEXT, INT, TIMESTAMP or UUID.").font(.caption).foregroundStyle(.secondary) }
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
