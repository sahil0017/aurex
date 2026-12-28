import SwiftUI

/// The state of the database, at a glance.
struct Overview: View {
    @EnvironmentObject var store: Store
    @Environment(\.tabActive) private var active
    @State private var facts: [(String, String)] = []
    @State private var sizes: [[Value]] = []
    @State private var routes = ResultSet(json: [:])
    @State private var tasks = ResultSet(json: [:])
    @State private var error: String?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 14) {
                if let error { Problem(text: error) }
                HStack(spacing: 0) {
                    ForEach(Array(facts.enumerated()), id: \.offset) { i, f in
                        if i > 0 { Divider() }
                        VStack(alignment: .leading, spacing: 2) {
                            Text(f.0).font(.caption).foregroundStyle(.secondary)
                            Text(f.1).font(.title3.weight(.semibold)).monospacedDigit()
                        }
                        .frame(maxWidth: .infinity, alignment: .leading).padding(.horizontal, 12).padding(.vertical, 8)
                    }
                }
                .fixedSize(horizontal: false, vertical: true)
                .overlay(RoundedRectangle(cornerRadius: 4).strokeBorder(.separator))
                panel("Needs review", count: store.stale.count + store.disputed.count, action: ("Review", { store.page = .review })) {
                    let waiting = store.stale + store.disputed
                    if waiting.isEmpty { note("Nothing on \(store.branch) is stale or contradicted.") } else {
                        table(["id", "claim", "state", "source"], waiting.prefix(8).map { [.text($0.id), .text($0.title), .text($0.state + ": " + $0.because), .text($0.source)] }) {
                            store.show(claim: waiting[$0])
                        }
                    }
                }
                panel("Collections", count: store.collections.count, action: ("New…", { store.form = .collection })) {
                    if sizes.isEmpty { note("No collections yet.") } else {
                        table(["collection", "records", "fields", "indexes", "refers to"], sizes) { store.page = .collection(store.collections[$0].name) }
                    }
                }
                HStack(alignment: .top, spacing: 14) {
                    panel("Tasks", count: tasks.rows.count, action: ("Assign…", { store.form = .task })) {
                        if tasks.rows.isEmpty { note("No tasks yet.") } else {
                            table(["task", "title", "agent", "state"], tasks.records.map { r in ["task", "title", "agent", "state"].map { r[$0] } }) { _ in store.page = .tasks }
                        }
                    }
                    panel("Query activity", count: nil, action: ("Health", { store.page = .health })) {
                        if routes.rows.isEmpty { note("No knowledge queries since the database was opened.") } else { table(routes.columns, routes.rows) { _ in store.page = .health } }
                    }
                }
            }
            .padding(12)
        }
        .task(id: "\(active) \(store.revision)") { if active { await load() } }
    }

    private func note(_ s: String) -> some View { Text(s).font(.callout).foregroundStyle(.secondary).padding(10) }

    private func table(_ columns: [String], _ rows: [[Value]], open: @escaping (Int) -> Void) -> some View {
        Grid(columns: columns, rows: rows, numbersFrom: nil, onOpen: open).frame(height: CGFloat(min(rows.count, 12)) * 21 + 32)
    }

    private func panel<V: View>(_ title: String, count: Int?, action: (String, () -> Void), @ViewBuilder _ content: () -> V) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack {
                Text(title + (count.map { " (\($0))" } ?? "")).font(.callout.weight(.semibold))
                Spacer()
                Button(action.0, action: action.1).controlSize(.small)
            }
            .padding(.horizontal, 10).frame(height: 28).background(.quaternary.opacity(0.35))
            Divider()
            content()
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .clipShape(RoundedRectangle(cornerRadius: 4)).overlay(RoundedRectangle(cornerRadius: 4).strokeBorder(.separator))
    }

    private func load() async {
        do {
            let counted = store.collections.prefix(50)
            let r = try await store.readAll("INSPECT SOURCES; INSPECT DECISIONS; INSPECT TASKS; INSPECT GRAPH; INSPECT ROUTER"
                + counted.map { "; FIND COUNT(*) IN \(AQL.name($0.name))" }.joined())
            guard !Task.isCancelled, r.count == 5 + counted.count else { return }
            let sum = { (s: ResultSet, c: String) in s.records.reduce(0) { $0 + $1.int(c) } }
            let decisions = r[1].rows.count
            sizes = zip(counted, r[5...]).map { c, n in
                [.text(c.name), n.rows.first?.first ?? .null, .int(Int64(c.fields.count)), .int(Int64(c.indexes.count)),
                 .text(c.fields.map(\.references).filter { !$0.isEmpty }.joined(separator: ", "))]
            }
            facts = [("Records", sizes.reduce(0) { $0 + Int($1[1].number ?? 0) }.formatted()), ("Claims recorded", max(0, sum(r[0], "claims") - decisions).formatted()),
                     ("Decisions", decisions.formatted()), ("Relations", sum(r[3], "edges").formatted()), ("Agents", store.agents.count.formatted()),
                     ("Open branches", store.openBranches.count.formatted()), ("Size on disk", await Self.size(of: store.directory))]
            (tasks, routes, error) = (r[2], r[4], nil)
        } catch { if !Task.isCancelled { self.error = error.localizedDescription } }
    }

    /// Not on the main thread, as there may be many files.
    nonisolated private static func size(of dir: URL?) async -> String {
        guard let dir else { return "" }
        let files = FileManager.default.enumerator(at: dir, includingPropertiesForKeys: [.fileSizeKey])?.compactMap { $0 as? URL } ?? []
        return files.reduce(Int64(0)) { $0 + Int64((try? $1.resourceValues(forKeys: [.fileSizeKey]).fileSize) ?? 0) }.formatted(.byteCount(style: .file))
    }
}
