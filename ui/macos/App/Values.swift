import SwiftUI

/// Shows or hides the panel with the whole of a value.
struct ValueToggle: View {
    @EnvironmentObject var store: Store
    var body: some View {
        Toggle(isOn: $store.viewingValue) { Image(systemName: "sidebar.trailing") }.toggleStyle(.button)
            .help("Show the whole value of the chosen cell (Space)").accessibilityLabel("Show value")
    }
}

/// A grid with the value of its focused cell beside it, if wanted.
struct WithValue<Content: View>: View {
    var columns: [String]
    var rows: [[Value]]
    var types: [String] = []
    var focus: Cell?
    var onEdit: ((Int, Int, String?) -> Void)?
    @ViewBuilder var content: Content
    @EnvironmentObject var store: Store

    var body: some View {
        HSplitView {
            content.frame(minWidth: 260, maxWidth: .infinity, maxHeight: .infinity).layoutPriority(1)
            if store.viewingValue {
                Group {
                    if let c = focus, c.row < rows.count, c.column < rows[c.row].count, c.column < columns.count {
                        let v = rows[c.row][c.column]
                        ValuePanel(name: columns[c.column], type: c.column < types.count ? types[c.column].lowercased() : "", value: v,
                                   onEdit: onEdit.map { edit in { edit(c.row, c.column, $0) } })
                            .id("\(c.row) \(c.column) \(v.hashValue)")
                    } else {
                        Text("Click a cell to see its whole value.").font(.callout).foregroundStyle(.secondary).padding()
                            .frame(maxWidth: .infinity, maxHeight: .infinity)
                    }
                }
                .frame(minWidth: 270, idealWidth: 300, maxWidth: 520, maxHeight: .infinity)
            }
        }
    }
}

struct ValuePanel: View {
    var name: String
    var type: String
    var value: Value
    /// Receives new text, or nil for no value. Nil if it cannot be changed.
    var onEdit: ((String?) -> Void)?
    @State private var text = ""
    @State private var pretty = false

    /// The value set out over several lines, if it is a JSON object or list.
    static func formatted(_ s: String) -> String? {
        guard let c = s.first(where: { !$0.isWhitespace }), "{[".contains(c), let o = try? JSONSerialization.jsonObject(with: Data(s.utf8)),
              let d = try? JSONSerialization.data(withJSONObject: o, options: [.prettyPrinted, .withoutEscapingSlashes, .sortedKeys]) else { return nil }
        return String(decoding: d, as: UTF8.self)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 6) {
                Text(name).font(.callout.weight(.semibold)).lineLimit(1)
                Text(type).font(.caption).foregroundStyle(.secondary)
                Spacer()
                if Self.formatted(value.display) != nil { Toggle("Format JSON", isOn: $pretty).toggleStyle(.button) }
                Button { NSPasteboard.general.clearContents(); NSPasteboard.general.setString(value.display, forType: .string) } label: { Image(systemName: "doc.on.doc") }
                    .help("Copy").accessibilityLabel("Copy value").disabled(value == .null)
            }
            .controlSize(.small).padding(.horizontal, 10).frame(height: 28).background(.quaternary.opacity(0.35))
            Divider()
            if onEdit != nil && !pretty {
                TextEditor(text: $text).font(.system(size: 12, design: .monospaced)).scrollContentBackground(.hidden).padding(6)
            } else {
                ScrollView {
                    Text(value == .null ? "null" : pretty ? Self.formatted(value.display) ?? value.display : value.display)
                        .font(.system(size: 12, design: .monospaced)).foregroundStyle(value == .null ? .tertiary : .primary)
                        .textSelection(.enabled).frame(maxWidth: .infinity, alignment: .topLeading).padding(10)
                }
            }
            Divider()
            HStack {
                Text(value == .null ? "null" : "\(value.display.count.formatted()) \(value.display.count == 1 ? "character" : "characters")").font(.caption).foregroundStyle(.secondary).lineLimit(1)
                Spacer()
                if let onEdit, !pretty {
                    Button("Set to Null") { onEdit(nil) }.fixedSize().disabled(value == .null)
                    Button("Apply") { onEdit(text) }.disabled(text == value.display).help("Adds it to the unsaved changes")
                }
            }
            .controlSize(.small).padding(.horizontal, 10).frame(height: 30)
        }
        .onAppear { text = value.display }
    }
}

/// The steps of a plan from first to last, with what each passes on.
struct PlanDiagram: View {
    var steps: [PlanStep]

    var body: some View {
        let slowest = PlanStep.slowest(steps), most = steps.compactMap(\.milliseconds).max() ?? 0
        ScrollView {
            VStack(spacing: 0) {
                ForEach(steps) { s in
                    if s.id > 0 {
                        HStack(spacing: 6) {
                            Image(systemName: "arrow.down").foregroundStyle(.secondary)
                            if let n = steps[s.id - 1].actual ?? steps[s.id - 1].estimate {
                                Text("\(steps[s.id - 1].actual == nil ? "about " : "")\(n.formatted())").font(.caption).monospacedDigit().foregroundStyle(.secondary)
                            }
                        }
                        .frame(height: 24)
                    }
                    card(s, slow: s.id == slowest, most: most)
                }
            }
            .padding(16).frame(maxWidth: .infinity)
        }
    }

    private func card(_ s: PlanStep, slow: Bool, most: Double) -> some View {
        HStack(alignment: .top, spacing: 10) {
            Image(systemName: symbol(s)).foregroundStyle(slow || s.readsEverything ? Color.orange : .accentColor).frame(width: 22)
            VStack(alignment: .leading, spacing: 5) {
                Text(s.what.capitalizedFirst).textSelection(.enabled).fixedSize(horizontal: false, vertical: true)
                HStack(spacing: 12) {
                    if let n = s.actual { Text("\(n.formatted()) found") }
                    if let n = s.estimate { Text("\(n.formatted()) expected") }
                    if slow { Text("Slowest step").foregroundStyle(.orange) }
                    if s.readsEverything { Text("No index").foregroundStyle(.orange) }
                    if s.misjudged { Text("Poor estimate").foregroundStyle(.red) }
                }
                .font(.caption).monospacedDigit().foregroundStyle(.secondary)
                if let ms = s.milliseconds, most > 0 {
                    HStack(spacing: 8) {
                        GeometryReader { g in
                            Capsule().fill(.quaternary)
                            Capsule().fill(slow ? Color.orange : .accentColor).frame(width: max(2, g.size.width * ms / most))
                        }
                        .frame(height: 5)
                        Text(String(format: "%.3f ms", ms)).font(.caption).monospacedDigit().foregroundStyle(.secondary).frame(width: 80, alignment: .trailing)
                    }
                }
            }
        }
        .padding(12).frame(maxWidth: 560, alignment: .leading)
        .background(.background, in: RoundedRectangle(cornerRadius: 8))
        .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(slow ? AnyShapeStyle(Color.orange) : AnyShapeStyle(.separator)))
        .accessibilityElement(children: .combine)
    }

    private func symbol(_ s: PlanStep) -> String {
        for (word, name) in [("read every", "tablecells"), ("look up", "bolt"), ("sort", "arrow.up.arrow.down"), ("rank", "arrow.up.arrow.down"), ("work out", "sum"),
                             ("rule out", "line.3.horizontal.decrease"), ("keep", "line.3.horizontal.decrease"), ("compare", "point.3.filled.connected.trianglepath.dotted")]
        where s.what.hasPrefix(word) { return name }
        return "doc.text"
    }
}
