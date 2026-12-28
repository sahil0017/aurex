import SwiftUI

/// Everything on this branch that someone should look at, with what is needed to settle it.
struct Review: View {
    @EnvironmentObject var store: Store
    @State private var changes: [String: Change] = [:]
    @State private var revising: Claim?
    @State private var withdrawing: Claim?

    /// How the thing a claim rests on changed.
    struct Change { var before, after, reason, who: String }

    var body: some View {
        VStack(spacing: 0) {
            PageHeader(title: "Review", subtitle: summary) {}
            Divider()
            if store.stale.isEmpty && store.disputed.isEmpty {
                ContentUnavailableView("All settled", systemImage: "checkmark.circle", description: Text("Nothing on \(store.branch) is stale or contradicted. New trouble will appear here by itself."))
            } else {
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 14) {
                        if !conflicts.isEmpty { heading("Contradictions", "They cannot all be true. Keeping one withdraws those that contradict it.") }
                        ForEach(conflicts, id: \.topic) { conflict($0.topic, $0.claims) }
                        if !ordered.isEmpty { heading("Stale", "What these rest on has changed since they were made.").padding(.top, conflicts.isEmpty ? 0 : 10) }
                        ForEach(ordered) { stale($0) }
                    }
                    .padding(12).frame(maxWidth: 1000).frame(maxWidth: .infinity, alignment: .leading)
                }
            }
        }
        .animation(.default, value: store.stale.map(\.id) + store.disputed.map(\.id))
        .task(id: "\(store.revision) \(store.stale.hashValue)") { await explain() }
        .sheet(item: $revising) { Revise(claim: $0) }
        .sheet(item: $withdrawing) { Withdraw(claim: $0, dependents: nil) }
    }

    private var summary: String {
        let n = conflicts.count, m = store.stale.count
        if n + m == 0 { return "What needs someone to look at it" }
        return [n == 0 ? "" : n == 1 ? "1 contradiction" : "\(n) contradictions", m == 0 ? "" : "\(m) stale"].filter { !$0.isEmpty }.joined(separator: ", ")
    }

    private var conflicts: [(topic: String, claims: [Claim])] {
        Dictionary(grouping: store.disputed) { c in c.parts.map { "\($0.subject).\($0.attribute)" } ?? c.title }
            .map { ($0.key, $0.value.sorted { $0.confidence > $1.confidence }) }.sorted { $0.topic < $1.topic }
    }

    /// Those that can be settled now come first. The rest wait for something above them.
    private var ordered: [Claim] { store.stale.filter { $0.waitsFor == nil } + store.stale.filter { $0.waitsFor != nil } }

    private func heading(_ title: String, _ help: String) -> some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(title).font(.headline)
            Text(help).font(.callout).foregroundStyle(.secondary)
        }
    }

    private func conflict(_ topic: String, _ claims: [Claim]) -> some View {
        Card {
            Text(topic).fontWeight(.semibold)
            LazyVGrid(columns: [GridItem(.adaptive(minimum: 220), spacing: 10)], alignment: .leading, spacing: 10) {
                ForEach(claims) { c in
                    VStack(alignment: .leading, spacing: 6) {
                        Text(c.parts?.value ?? c.title).font(.title3.weight(.semibold)).lineLimit(3)
                        Text("\(c.kind.capitalizedFirst) from \(c.source)").foregroundStyle(.secondary)
                        if !c.evidence.isEmpty { Text(c.evidence).font(.callout).foregroundStyle(.secondary).lineLimit(3) }
                        Confidence(value: c.confidence)
                        HStack {
                            Button("Keep This") { keep(c) }.disabled(!store.canWrite)
                            Button("Details") { store.show(claim: c) }.buttonStyle(.link)
                        }
                    }
                    .frame(maxWidth: .infinity, alignment: .leading).padding(12)
                    .background(.background.opacity(0.6), in: RoundedRectangle(cornerRadius: 8))
                    .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(.separator))
                }
            }
        }
    }

    private func stale(_ c: Claim) -> some View {
        Card {
            HStack(alignment: .firstTextBaseline) {
                KindIcon(kind: c.kind)
                Text(c.title).fontWeight(.semibold).textSelection(.enabled)
                Spacer()
                Text(c.id).foregroundStyle(.secondary)
            }
            if let w = c.waitsFor {
                Label("Rests on \(w), which has to be settled first.", systemImage: "hourglass").foregroundStyle(.secondary)
            } else if let cause = c.cause, let x = changes[cause] {
                VStack(alignment: .leading, spacing: 4) {
                    HStack(spacing: 8) {
                        Text(x.before).strikethrough(x.before != x.after).foregroundStyle(.secondary)
                        if x.before != x.after { Image(systemName: "arrow.right").accessibilityLabel("became"); Text(x.after).fontWeight(.medium) }
                    }
                    Text("\(cause) was changed by \(x.who)" + (x.reason.isEmpty ? "" : ": \(x.reason)")).font(.callout).foregroundStyle(.secondary)
                }
                .padding(10).frame(maxWidth: .infinity, alignment: .leading)
                .background(Color.yellow.opacity(0.1), in: RoundedRectangle(cornerRadius: 6))
            } else {
                Label(c.because.capitalizedFirst, systemImage: "arrow.triangle.2.circlepath").foregroundStyle(.secondary)
            }
            HStack {
                Button("Still Holds") { Task { await store.change("VALIDATE \(c.id)") } }.buttonStyle(.borderedProminent).disabled(c.waitsFor != nil || !store.canWrite)
                if !c.isDecision { Button("Revise…") { revising = c }.disabled(!store.canWrite) }
                Button("Withdraw…") { withdrawing = c }.disabled(!store.canWrite)
                Spacer()
                Button("Details") { store.show(claim: c) }.buttonStyle(.link)
            }
        }
    }

    private func keep(_ c: Claim) {
        guard let p = c.parts else { return }
        Task { await store.change("RECONCILE \(AQL.name(p.subject)).\(AQL.name(p.attribute)) PREFER \(c.id)") }
    }

    private func explain() async {
        let causes = Array(Set(store.stale.filter { $0.waitsFor == nil }.compactMap(\.cause))).sorted().prefix(40)
        guard !causes.isEmpty, let r = try? await store.readAll(causes.map { "HISTORY \($0)" }.joined(separator: "; ")),
              r.count == causes.count, !Task.isCancelled else { return }
        for (id, h) in zip(causes, r) {
            guard let last = h.records.last else { continue }
            let before = h.records.count > 1 ? h.records[h.records.count - 2] : last
            changes[id] = Change(before: before.text("claim"), after: last.text("claim"), reason: last.text("reason"), who: last.text("agent"))
        }
    }
}

struct Card<Content: View>: View {
    @ViewBuilder var content: Content
    var body: some View {
        VStack(alignment: .leading, spacing: 10) { content }
            .frame(maxWidth: .infinity, alignment: .leading).controlSize(.small).padding(10)
            .overlay(RoundedRectangle(cornerRadius: 4).strokeBorder(.separator))
    }
}
