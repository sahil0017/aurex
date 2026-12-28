import SwiftUI

struct Query: View {
    @ObservedObject var tab: QueryTab
    @EnvironmentObject var store: Store
    @State private var selected = ""
    @State private var suggestions: [String] = []
    @State private var caret = "Ln 1, Col 1"
    @State private var focus: Cell?
    @State private var place = 0
    /// How the rows shown are sorted. Nil leaves them as the query has them.
    @State private var order: (field: String, ascending: Bool)?
    @AppStorage("planAsTable") private var planAsTable = false

    var body: some View {
        VSplitView {
            VStack(spacing: 0) {
                toolbar
                Divider()
                Editor(text: $tab.text, selected: $selected, names: names, mark: tab.mark, suggestions: $suggestions, caret: $caret, place: $place)
                if let first = suggestions.first {
                    HStack(spacing: 8) {
                        Text("Tab").font(.caption2).padding(.horizontal, 5).overlay(RoundedRectangle(cornerRadius: 3).strokeBorder(.secondary))
                        Text(first).font(.caption.monospaced())
                        Text(suggestions.dropFirst().joined(separator: "   ")).font(.caption.monospaced()).foregroundStyle(.secondary)
                        Spacer()
                    }
                    .lineLimit(1).padding(.horizontal, 10).frame(height: 22).background(.quaternary.opacity(0.4))
                }
            }
            .frame(minHeight: 210)
            output.frame(maxWidth: .infinity, minHeight: 200, maxHeight: .infinity).layoutPriority(1)
        }
    }

    private var toolbar: some View {
        HStack(spacing: 6) {
            // Before ⌘↩, which would otherwise take this too.
            Button("") { runCurrent() }.keyboardShortcut(.return, modifiers: [.command, .shift]).disabled(!ready).frame(width: 0).opacity(0).accessibilityHidden(true)
            Button { run() } label: { Label(selected.isEmpty ? "Run" : "Run Selection", systemImage: "play.fill") }
                .keyboardShortcut(.return).disabled(!ready).buttonStyle(.borderedProminent).help("Run everything, or what is selected (F5 or ⌘↩)")
            Button("Run Current") { runCurrent() }
                .disabled(!ready || !selected.isEmpty).help("Run only the statement the cursor is in (⇧⌘↩)")
            Button { tab.stop() } label: { Label(tab.stopping ? "Stopping…" : "Stop", systemImage: "stop.fill") }
                .keyboardShortcut(".").disabled(!tab.running || tab.stopping).help("Stop what is running (⌘.)")
            Menu {
                Button("Explain") { explain("EXPLAIN ") }
                Button("Explain with Counts and Times") { explain("EXPLAIN ANALYZE ") }
            } label: { Label("Explain", systemImage: "list.bullet.indent") } primaryAction: { explain("EXPLAIN ") }
                .fixedSize().disabled(!ready).help("Show how it would run")
            Divider().frame(height: 14)
            Menu {
                Button("Begin") { begin("BEGIN") }
                Button("Begin Concurrent") { begin("BEGIN CONCURRENT") }
            } label: { Text("Begin") } primaryAction: { begin("BEGIN") }
                .fixedSize().disabled(tab.inTransaction || tab.running)
                .help("Start a transaction. Others can write during a concurrent one, so its COMMIT may ask you to run it again.")
            Button { Task { await tab.run("COMMIT") } } label: { Text("Commit") }.disabled(!tab.inTransaction || tab.running)
            Button { Task { await tab.run("ROLLBACK") } } label: { Text("Roll Back") }.disabled(!tab.inTransaction || tab.running)
            if tab.inTransaction {
                Text(tab.blocking ? "IN TRANSACTION" : "IN CONCURRENT TRANSACTION").font(.caption2.weight(.semibold)).foregroundStyle(tab.blocking ? .orange : .secondary)
                    .help((tab.blocking ? "Nobody else can write until it ends." : "Others can write meanwhile. If they change what it depends on, COMMIT saves nothing and asks you to run it again.")
                        + " It is rolled back after \(tab.patience.text) without activity.")
            }
            Spacer()
            Menu {
                Button("Save as New Query…") { store.askToSave(tab, new: true) }
                Button("Save to File…") { store.saveToFile(tab) }
                Divider()
                Button("Open File…") { store.chooseQueryFile() }
                if !store.saved.isEmpty { Menu("Open Saved Query") { ForEach(store.saved) { x in Button(x.name) { store.open(saved: x) } } } }
            } label: { Label("Save", systemImage: "square.and.arrow.down") } primaryAction: { store.askToSave(tab) }
                .fixedSize().help("Save the query (⌘S)")
            Button("") { store.askToSave(tab) }.keyboardShortcut("s").frame(width: 0).opacity(0).accessibilityHidden(true)
            Button { Task { await tab.run("HELP") } } label: { Image(systemName: "questionmark.circle") }.buttonStyle(.borderless)
                .help("The statements of AQL").accessibilityLabel("Language help")
            // F5, which people expect in a query tool.
            Button("") { run() }.keyboardShortcut(KeyEquivalent("\u{F708}"), modifiers: []).disabled(!ready).frame(width: 0).opacity(0).accessibilityHidden(true)
        }
        .controlSize(.small).padding(.horizontal, 10).frame(height: 34)
    }

    private func begin(_ how: String) { Task { await tab.run(how) } }
    private func run() { Task { await tab.run(target) } }
    private func runCurrent() {
        guard let r = AQL.statement(in: tab.text, at: place) else { return }
        Task { await tab.run((tab.text as NSString).substring(with: r), from: r.location) }
    }
    private func explain(_ how: String) { Task { await tab.run(target, explain: how) } }

    /// Collections and their fields, where they can be written without quotes.
    private var names: [String] {
        var seen = Set<String>()
        return store.collections.flatMap { [$0.name] + $0.fields.map(\.name) }.filter { AQL.short($0) == $0 && seen.insert($0).inserted }
    }

    private var target: String { selected.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty ? tab.text : selected }
    private var ready: Bool { !tab.running && !target.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }

    private var shown: ResultSet? { tab.tables.indices.contains(tab.shown) ? tab.tables[tab.shown] : nil }

    private var output: some View {
        VStack(spacing: 0) {
            HStack(spacing: 0) {
                ForEach(QueryTab.Panel.allCases, id: \.self) { p in
                    Button { tab.panel = p } label: {
                        Text(p.rawValue).font(.callout.weight(tab.panel == p ? .semibold : .regular)).foregroundStyle(tab.panel == p ? .primary : .secondary)
                            .padding(.horizontal, 12).frame(height: 28)
                            .overlay(alignment: .bottom) { if tab.panel == p { Rectangle().fill(Color.accentColor).frame(height: 2) } }
                            .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                }
                Spacer()
                if tab.running { ProgressView().controlSize(.small).padding(.trailing, 8) }
                if tab.panel == .data, let r = shown {
                    if tab.tables.count > 1 {
                        Picker("Result", selection: $tab.shown) {
                            ForEach(Array(tab.tables.enumerated()), id: \.offset) { i, t in Text("Result \(i + 1) (\(t.rows.count))").tag(i) }
                        }
                        .labelsHidden().fixedSize()
                    }
                    Menu {
                        Button("Copy") { NSPasteboard.general.clearContents(); NSPasteboard.general.setString(sorted(r).csv, forType: .string) }
                        Divider()
                        Button("CSV…") { store.export(sorted(r), named: tab.name ?? "query-\(tab.number)") }
                        Button("JSON…") { store.export(sorted(r), named: tab.name ?? "query-\(tab.number)", json: true) }
                    } label: { Text("Export") }.fixedSize().padding(.horizontal, 8)
                    ValueToggle().padding(.trailing, 8)
                }
                if tab.panel == .plan, tab.plan != nil {
                    Picker("Show as", selection: $planAsTable) { Text("Diagram").tag(false); Text("Table").tag(true) }
                        .pickerStyle(.segmented).labelsHidden().fixedSize().padding(.trailing, 8)
                }
            }
            .controlSize(.small).background(.quaternary.opacity(0.25))
            Divider()
            panel.frame(maxWidth: .infinity, maxHeight: .infinity)
            Divider()
            HStack(spacing: 16) {
                if tab.panel == .data, let r = shown { Text("\(r.rows.count.formatted()) \(r.rows.count == 1 ? "row" : "rows")") }
                if let t = tab.time { Text(String(format: "%.1f ms", t)) }
                Spacer()
                Text(caret)
            }
            .font(.caption).monospacedDigit().foregroundStyle(.secondary).padding(.horizontal, 10).frame(height: 20)
        }
    }

    @ViewBuilder private var panel: some View {
        switch tab.panel {
        case .data:
            if let r = shown.map(sorted) {
                WithValue(columns: r.columns, rows: r.rows, focus: focus) {
                    Grid(columns: r.columns, rows: r.rows, sortable: Set(r.columns), onSort: { (order, focus) = (($0, $1), nil) }, focus: $focus,
                         sorted: order, onInspect: { store.viewingValue.toggle() })
                }
                .onChange(of: r.id) { (focus, order) = (nil, nil) }
            } else { empty("Run a query to see its rows here (⌘↩).") }
        case .messages:
            if tab.messages.isEmpty { empty("No messages yet.") } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: 3) {
                        ForEach(tab.messages) { Text($0.text).foregroundStyle($0.failed ? Color.red : .primary) }
                    }
                    .font(.system(size: 11.5, design: .monospaced)).textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading).padding(10)
                }
            }
        case .plan:
            if let p = tab.plan {
                VStack(alignment: .leading, spacing: 0) {
                    if planAsTable { Grid(columns: p.columns, rows: p.rows, numbersFrom: nil) } else {
                        PlanDiagram(steps: p.records.enumerated().map { PlanStep($0, $1) })
                    }
                    ForEach(p.notices, id: \.self) { n in
                        HStack {
                            Label(n.capitalizedFirst, systemImage: "lightbulb").font(.callout).textSelection(.enabled)
                            // The advice ends with the statement that follows it.
                            if let at = n.range(of: "CREATE INDEX ") { Button("Open Statement") { store.newQuery(String(n[at.lowerBound...]) + ";") }.controlSize(.small) }
                        }
                        .padding(8)
                    }
                }
            } else { empty("Choose Explain to see how a FIND, RECALL, TRACE, PATH, UPDATE or REMOVE would run.") }
        case .history:
            List(store.history, id: \.self) { h in
                Text(h).font(.system(size: 11.5, design: .monospaced)).lineLimit(3).frame(maxWidth: .infinity, alignment: .leading).contentShape(Rectangle())
                    .onTapGesture(count: 2) { tab.text = h }
                    .contextMenu { Button("Put in Editor") { tab.text = h }; Button("Open in New Tab") { store.newQuery(h) } }
                    .help("Double-click to put it in the editor")
            }
            .listStyle(.plain)
        }
    }

    /// Only the rows shown are put in order, so the query need not run again.
    private func sorted(_ r: ResultSet) -> ResultSet {
        guard let order, let c = r.columns.firstIndex(of: order.field) else { return r }
        var out = r
        out.rows.sort { a, b in
            let (x, y) = (a[c], b[c])
            // What has no value comes last either way.
            if x == .null || y == .null { return x != .null }
            if let i = x.number, let j = y.number { return order.ascending ? i < j : i > j }
            let by = x.display.localizedStandardCompare(y.display)
            return order.ascending ? by == .orderedAscending : by == .orderedDescending
        }
        return out
    }

    private func empty(_ s: String) -> some View {
        Text(s).font(.callout).foregroundStyle(.secondary).frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}
