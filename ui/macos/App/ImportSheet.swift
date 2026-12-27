import SwiftUI

/// Chooses which columns go into which fields, and shows what will be added.
struct ImportSheet: View {
    var collection: Collection
    var from: String
    @EnvironmentObject var store: Store
    @Environment(\.dismiss) private var dismiss
    @State private var data: Import
    @State private var good: [[Value]] = []
    @State private var bad: [(line: Int, why: String)] = []
    @State private var skip = false
    @State private var added: Int?
    @State private var error: String?
    @StateObject private var ending = Ending()
    final class Ending: ObservableObject { var stop = false }

    init(collection: Collection, text: String, from: String) {
        (self.collection, self.from) = (collection, from)
        _data = State(initialValue: Import(text, into: collection.fields))
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            VStack(alignment: .leading, spacing: 3) {
                Text("Import into \(collection.name)").font(.title3.weight(.semibold))
                Text("\(data.rows.count.formatted()) rows from \(from)").foregroundStyle(.secondary)
            }
            Toggle("The first row has the names of the columns", isOn: Binding(get: { data.hasHeading }, set: { data.hasHeading = $0; data.match() }))
                .disabled(data.lines.isEmpty)
            ScrollView {
                VStack(spacing: 6) {
                    ForEach(collection.fields) { f in
                        HStack {
                            Text(f.name).frame(width: 150, alignment: .leading).lineLimit(1)
                            Text(f.type.lowercased() + (f.primaryKey ? ", key" : f.notNull ? ", required" : "")).font(.caption).foregroundStyle(.secondary).frame(width: 130, alignment: .leading)
                            Picker("Column for \(f.name)", selection: Binding(get: { data.columns[f.name] ?? -1 }, set: { data.columns[f.name] = $0 < 0 ? nil : $0 })) {
                                Text("No value").tag(-1)
                                ForEach(0..<data.width, id: \.self) { Text(data.heading($0)).tag($0) }
                            }
                            .labelsHidden()
                        }
                    }
                }
            }
            .frame(height: min(CGFloat(collection.fields.count) * 30, 210))
            Grid(columns: data.used.map(\.name), rows: Array(good.prefix(100)), types: data.used.map(\.type), numbersFrom: nil)
                .frame(height: 170).border(.separator)
            if !data.missing.isEmpty {
                Text("Choose a column for \(data.missing.map(\.name).joined(separator: ", ")), which must have a value.").foregroundStyle(.orange)
            } else if let first = bad.first {
                HStack(alignment: .firstTextBaseline) {
                    Text("\(bad.count.formatted()) \(bad.count == 1 ? "row does" : "rows do") not fit. Row \(first.line): \(first.why)").foregroundStyle(.orange)
                    Spacer()
                    Toggle(bad.count == 1 ? "Leave it out" : "Leave them out", isOn: $skip)
                }
            }
            if let error { Problem(text: error) }
            HStack {
                if let added { ProgressView(value: Double(added), total: Double(max(good.count, 1))).frame(width: 220) }
                else { Text("All rows are added together, or none if any is refused.").font(.caption).foregroundStyle(.secondary) }
                Spacer()
                Button("Cancel", role: .cancel) { ending.stop = true; dismiss() }.keyboardShortcut(.cancelAction)
                Button("Import \(good.count.formatted()) \(good.count == 1 ? "Row" : "Rows")") { start() }.keyboardShortcut(.defaultAction)
                    .disabled(good.isEmpty || !data.missing.isEmpty || !bad.isEmpty && !skip || added != nil)
            }
        }
        .padding(20).frame(width: 720)
        .task(id: "\(data.hasHeading) \(data.columns)") { await convert() }
        .onDisappear { ending.stop = true }
    }

    private func convert() async {
        let d = data
        guard d.missing.isEmpty else { (good, bad) = ([], []); return }
        let (g, b) = await Task.detached { () -> ([[Value]], [(line: Int, why: String)]) in
            var g: [[Value]] = [], b: [(line: Int, why: String)] = []
            for (i, r) in d.rows.enumerated() {
                do { g.append(try d.values(r)) } catch { b.append((i + 1, error.localizedDescription)) }
            }
            return (g, b)
        }.value
        if !Task.isCancelled { (good, bad) = (g, b) }
    }

    private func start() {
        (added, error) = (0, nil)
        let ending = ending
        Task {
            error = await store.add(good, to: collection.name, fields: data.used) { n in added = n; return !ending.stop }
            added = nil
            if error == nil { dismiss() }
        }
    }
}
