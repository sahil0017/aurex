import SwiftUI

/// Goes to any page, claim, collection, entity or action by typing part of its name.
struct Palette: View {
    @EnvironmentObject var store: Store
    @State private var text = ""
    @State private var chosen = 0
    @State private var claims: [Claim] = []
    @State private var entities: [String] = []

    struct Item: Identifiable {
        var title: String, detail: String, symbol: String
        var run: () -> Void
        var id: String { detail + "\u{0}" + title }
    }

    var body: some View {
        let items = found
        VStack(spacing: 0) {
            HStack(spacing: 10) {
                Image(systemName: "magnifyingglass").foregroundStyle(.secondary)
                KeyField(text: $text, placeholder: "Go to a page, claim, table or action") { key in
                    switch key {
                    case .up: chosen = max(0, chosen - 1)
                    case .down: chosen = min(items.count - 1, chosen + 1)
                    case .enter: if items.indices.contains(chosen) { go(items[chosen]) }
                    case .escape: store.searching = false
                    }
                }
            }
            .padding(14)
            Divider()
            ScrollViewReader { reader in
                ScrollView {
                    VStack(spacing: 0) {
                        if items.isEmpty { Text("Nothing matches “\(text)”.").foregroundStyle(.secondary).padding(20) }
                        ForEach(Array(items.enumerated()), id: \.element.id) { i, item in
                            Button { go(item) } label: {
                                HStack(spacing: 10) {
                                    Image(systemName: item.symbol).frame(width: 20)
                                    Text(item.title).lineLimit(1)
                                    Spacer()
                                    Text(item.detail).font(.callout).opacity(0.7)
                                }
                                .foregroundStyle(i == chosen ? Color.white : .primary)
                                .padding(.horizontal, 12).padding(.vertical, 7)
                                .background(i == chosen ? Color.accentColor : .clear, in: RoundedRectangle(cornerRadius: 6))
                                .contentShape(Rectangle())
                            }
                            .buttonStyle(.plain).id(i)
                        }
                    }
                    .padding(6)
                }
                .onChange(of: chosen) { reader.scrollTo(chosen) }
            }
            .frame(maxHeight: 340).fixedSize(horizontal: false, vertical: true)
        }
        .frame(width: 580)
        .background(.regularMaterial, in: RoundedRectangle(cornerRadius: 12))
        .background(Color(nsColor: .windowBackgroundColor).opacity(0.6), in: RoundedRectangle(cornerRadius: 12))
        .overlay(RoundedRectangle(cornerRadius: 12).strokeBorder(.separator))
        .shadow(radius: 24, y: 10)
        .onExitCommand { store.searching = false }
        .onChange(of: text) { chosen = 0 }
        .task { entities = (try? await store.read("INSPECT ENTITIES").records.map { $0.text("entity") }) ?? [] }
        .task(id: text) {
            let t = text.trimmingCharacters(in: .whitespaces)
            guard t.count > 1 else { claims = []; return }
            try? await Task.sleep(nanoseconds: 120_000_000)
            guard !Task.isCancelled else { return }
            let isID = t.wholeMatch(of: #/k\d+/#) != nil
            if let r = try? await store.read("RECALL * \(isID ? "WHERE id = $1" : "MATCHING $1") INCLUDE ALL LIMIT 12", [.text(t)]), !Task.isCancelled {
                claims = r.records.map(Claim.init)
            }
        }
    }

    private func go(_ i: Item) {
        store.searching = false
        i.run()
    }

    private var found: [Item] {
        var all: [Item] = []
        for p in [Page.overview, .review, .claims, .decisions, .relations, .tasks, .branches, .health] {
            all.append(Item(title: store.title(p), detail: "Page", symbol: store.symbol(p)) { store.page = p })
        }
        all.append(Item(title: "New Query", detail: "Action", symbol: "terminal") { store.newQuery() })
        for p in store.tabs { if case .query = p { all.append(Item(title: store.title(p), detail: "Tab", symbol: "terminal") { store.page = p }) } }
        for c in store.collections { all.append(Item(title: c.name, detail: "Table", symbol: "tablecells") { store.page = .collection(c.name) }) }
        for v in store.views { all.append(Item(title: v.name, detail: "View", symbol: "eye") { store.page = .view(v.name) }) }
        for x in store.saved { all.append(Item(title: x.name, detail: "Saved query", symbol: "bookmark") { store.open(saved: x) }) }
        for f in Store.Form.allCases where store.canWrite || ![.claim, .decision].contains(f) {
            all.append(Item(title: f.rawValue + "…", detail: "Action", symbol: "plus") { store.form = f })
        }
        for b in store.openBranches where b.name != store.branch {
            all.append(Item(title: "Switch to \(b.name)", detail: "Branch", symbol: "arrow.triangle.branch") { Task { await store.use(branch: b.name) } })
        }
        let words = text.split(separator: " ")
        guard !words.isEmpty else { return all }
        for e in entities { all.append(Item(title: e, detail: "Entity", symbol: "circle.hexagongrid") { store.show(entity: e) }) }
        let named = all.filter { i in words.allSatisfy { i.title.localizedCaseInsensitiveContains($0) } }
        // What begins with the text is most likely meant.
        let first = named.filter { $0.title.lowercased().hasPrefix(text.lowercased()) }
        let rest = named.filter { !$0.title.lowercased().hasPrefix(text.lowercased()) }
        return Array((first + rest).prefix(20)) + claims.map { c in
            Item(title: c.title, detail: c.id, symbol: c.isDecision ? "signpost.right" : "text.quote") { store.show(claim: c) }
        }
    }
}

/// Takes the keyboard as soon as it is in a window.
final class EagerField: NSTextField {
    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        guard window != nil else { return }
        DispatchQueue.main.async { [weak self] in if let self { self.window?.makeFirstResponder(self) } }
    }
}

/// A text field that passes on the keys that move through a list below it.
struct KeyField: NSViewRepresentable {
    enum Key { case up, down, enter, escape }
    @Binding var text: String
    var placeholder: String
    var onKey: (Key) -> Void

    func makeCoordinator() -> Coordinator { Coordinator(self) }
    func makeNSView(context: Context) -> NSTextField {
        let f = EagerField()
        f.isBordered = false
        f.drawsBackground = false
        f.focusRingType = .none
        f.font = .systemFont(ofSize: 17)
        f.placeholderString = placeholder
        f.delegate = context.coordinator
        return f
    }
    func updateNSView(_ f: NSTextField, context: Context) {
        context.coordinator.parent = self
        if f.stringValue != text { f.stringValue = text }
    }

    @MainActor final class Coordinator: NSObject, NSTextFieldDelegate {
        var parent: KeyField
        init(_ p: KeyField) { parent = p }
        func controlTextDidChange(_ n: Notification) { parent.text = (n.object as? NSTextField)?.stringValue ?? "" }
        func control(_ c: NSControl, textView: NSTextView, doCommandBy s: Selector) -> Bool {
            switch s {
            case #selector(NSResponder.moveUp): parent.onKey(.up)
            case #selector(NSResponder.moveDown): parent.onKey(.down)
            case #selector(NSResponder.insertNewline): parent.onKey(.enter)
            case #selector(NSResponder.cancelOperation): parent.onKey(.escape)
            default: return false
            }
            return true
        }
    }
}
