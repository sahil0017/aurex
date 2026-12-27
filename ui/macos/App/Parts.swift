import SwiftUI

struct ToastView: View {
    @EnvironmentObject var store: Store
    var body: some View {
        if let t = store.toast {
            HStack(alignment: .top, spacing: 10) {
                Image(systemName: t.notes.isEmpty ? "checkmark.circle.fill" : "info.circle.fill")
                    .foregroundStyle(t.notes.isEmpty ? .green : .orange)
                VStack(alignment: .leading, spacing: 3) {
                    Text(t.text)
                    ForEach(t.notes, id: \.self) { Text($0.capitalizedFirst).font(.callout).foregroundStyle(.secondary) }
                }
                .textSelection(.enabled)
                Button { store.toast = nil } label: { Image(systemName: "xmark") }
                    .buttonStyle(.plain).foregroundStyle(.secondary).accessibilityLabel("Dismiss")
            }
            .padding(12)
            .background(.regularMaterial, in: RoundedRectangle(cornerRadius: 10))
            .overlay(RoundedRectangle(cornerRadius: 10).strokeBorder(.separator))
            .frame(maxWidth: 560)
            .padding(16)
            .task(id: t.id) {
                // Consequences deserve longer than a plain confirmation.
                try? await Task.sleep(nanoseconds: t.notes.isEmpty ? 3_000_000_000 : 9_000_000_000)
                if !Task.isCancelled, store.toast?.id == t.id { store.toast = nil }
            }
        }
    }
}

struct StateBadge: View {
    var state: String
    static func colour(_ s: String) -> Color {
        switch s {
        case "active", "open", "merged", "done", "unchanged": return .green
        case "disputed": return .orange
        case "stale": return .yellow
        case "invalidated", "discarded": return .red
        default: return .gray
        }
    }
    var body: some View {
        HStack(spacing: 4) {
            Circle().fill(Self.colour(state)).frame(width: 7, height: 7)
            Text(state).font(.caption)
        }
        .padding(.horizontal, 7).padding(.vertical, 2)
        .background(Self.colour(state).opacity(0.14), in: Capsule())
    }
}

struct KindIcon: View {
    var kind: String
    private var symbol: String {
        switch kind {
        case "fact": return "checkmark.seal"
        case "observation": return "eye"
        case "hypothesis": return "questionmark.circle"
        case "inference": return "arrow.triangle.turn.up.right.diamond"
        case "decision": return "signpost.right"
        case "record": return "tablecells"
        default: return "circle"
        }
    }
    var body: some View {
        Image(systemName: symbol).foregroundStyle(.secondary).frame(width: 20).help(kind).accessibilityLabel(kind)
    }
}

struct Confidence: View {
    var value: Double
    var body: some View {
        HStack(spacing: 6) {
            ProgressView(value: min(max(value, 0), 1)).progressViewStyle(.linear).frame(width: 44)
            Text(value, format: .percent.precision(.fractionLength(0))).font(.caption).monospacedDigit()
                .foregroundStyle(.secondary).frame(width: 34, alignment: .trailing)
        }
        .help("Confidence, taking into account trust in the source and what the claim rests on")
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("Confidence \(Int(value * 100)) percent")
    }
}

struct ClaimRow: View {
    var claim: Claim
    var body: some View {
        HStack(spacing: 8) {
            KindIcon(kind: claim.kind)
            VStack(alignment: .leading, spacing: 2) {
                Text(claim.title).lineLimit(2)
                Text([claim.id, claim.source, claim.because].filter { !$0.isEmpty }.joined(separator: " · "))
                    .font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer(minLength: 8)
            if claim.state != "active" { StateBadge(state: claim.state) }
            Confidence(value: claim.confidence)
        }
        .padding(.vertical, 3)
    }
}

/// Heading of a page, with its actions at the right.
struct PageHeader<Actions: View>: View {
    var title: String
    var subtitle = ""
    @ViewBuilder var actions: Actions
    var body: some View {
        HStack(alignment: .firstTextBaseline) {
            Text(title).font(.headline)
            Text(subtitle).font(.callout).foregroundStyle(.secondary).lineLimit(1)
            Spacer()
            actions
        }
        .controlSize(.small).padding(.horizontal, 12).frame(height: 36)
    }
}

struct Problem: View {
    var text: String
    var body: some View {
        Label(text.capitalizedFirst, systemImage: "exclamationmark.octagon.fill")
            .foregroundStyle(.red).textSelection(.enabled)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(10)
            .background(Color.red.opacity(0.08), in: RoundedRectangle(cornerRadius: 8))
    }
}

/// A form in a sheet, which stays open if saving fails.
struct Sheet<Content: View>: View {
    @EnvironmentObject var store: Store
    @Environment(\.dismiss) private var dismiss
    var title: String
    var action: String
    var ready = true
    var width: CGFloat = 480
    /// Returns whether to close.
    var save: () async throws -> Bool
    @ViewBuilder var content: Content
    @State private var error: String?
    @State private var busy = false

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text(title).font(.title3.weight(.semibold)).padding([.horizontal, .top], 20)
            Form { content }.formStyle(.grouped)
            if let e = error ?? store.problem { Problem(text: e).padding(.horizontal, 20) }
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction)
                Button(action) {
                    busy = true
                    (error, store.problem) = (nil, nil)
                    Task {
                        do { if try await save() { dismiss() } } catch { self.error = error.localizedDescription }
                        // Shown here, since an alert cannot appear under a sheet.
                        if let p = store.problem { (error, store.problem) = (p, nil) }
                        busy = false
                    }
                }
                .keyboardShortcut(.defaultAction).disabled(!ready || busy)
            }
            .padding(20)
        }
        .frame(width: width)
        .frame(maxHeight: 640)
        .fixedSize(horizontal: false, vertical: true)
    }
}

/// A value whose type the user chooses.
struct LooseValue: Equatable {
    enum Kind: String, CaseIterable { case text = "Text", number = "Number", yesNo = "True or false" }
    var kind = Kind.text
    var text = ""

    init() {}
    /// From an AQL literal.
    init(literal: String) {
        switch literal {
        case "true", "false": (kind, text) = (.yesNo, literal)
        case _ where literal.hasPrefix("\""): text = AQL.takeName(literal[...]).0
        case _ where Double(literal) != nil: (kind, text) = (.number, literal)
        default: text = literal
        }
    }

    var ready: Bool { kind == .yesNo || !text.isEmpty }

    func value() throws -> Value {
        switch kind {
        case .text: return .text(text)
        case .yesNo: return .bool(text == "true")
        case .number:
            let t = text.trimmingCharacters(in: .whitespaces)
            if let i = Int64(t) { return .int(i) }
            guard let d = Double(t), d.isFinite else { throw Failure(message: "“\(text)” is not a number.") }
            return .double(d)
        }
    }
}

struct LooseValueField: View {
    @Binding var value: LooseValue
    var body: some View {
        Picker("Type", selection: $value.kind) {
            ForEach(LooseValue.Kind.allCases, id: \.self) { Text($0.rawValue).tag($0) }
        }
        if value.kind == .yesNo {
            Toggle("Value", isOn: Binding(get: { value.text == "true" }, set: { value.text = $0 ? "true" : "false" }))
        } else {
            TextField("Value", text: $value.text, axis: value.kind == .text ? .vertical : .horizontal)
        }
    }
}

/// An example or a remark in an empty field, faint enough not to pass for a value.
func hint(_ s: String) -> Text { Text(s).foregroundStyle(.tertiary) }

extension String {
    /// "2026-12-27T16:12:58Z" as a local date and time.
    var asDate: String {
        guard let d = try? Date(self, strategy: .iso8601) else { return self }
        return d.formatted(date: .abbreviated, time: .shortened)
    }
}
