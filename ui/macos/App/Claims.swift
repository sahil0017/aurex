import SwiftUI

struct Claims: View {
    var decisions: Bool
    @EnvironmentObject var store: Store
    @Environment(\.tabActive) private var active
    @State private var claims: [Claim] = []
    @State private var notices: [String] = []
    @State private var typed = ""
    @State private var search = ""
    @State private var show = "current"
    @State private var kind = ""
    @State private var error: String?
    @State private var loaded = false
    @State private var adding = false
    private let limit = 500

    init(decisions: Bool) {
        self.decisions = decisions
        // A decision whose basis moved is the one worth seeing.
        _show = State(initialValue: decisions ? "INCLUDE STALE" : "current")
    }

    var body: some View {
        VStack(spacing: 0) {
            PageHeader(title: decisions ? "Decisions" : "Claims",
                       subtitle: decisions ? "What was decided, and whether its basis still stands" : "What is believed on this branch, best supported first") {
                Button { adding = true } label: { Label(decisions ? "Record Decision…" : "New Claim…", systemImage: "plus") }
                    .disabled(!store.canWrite || store.asOf != nil)
            }
            HStack {
                TextField("Search words", text: $typed).textFieldStyle(.roundedBorder).frame(maxWidth: 280)
                    .onSubmit { search = typed }
                    .onChange(of: typed) { if typed.isEmpty { search = "" } }
                if !decisions {
                    Picker("Kind", selection: $kind) {
                        Text("Any kind").tag("")
                        ForEach(["fact", "observation", "hypothesis", "inference"], id: \.self) { Text($0.capitalizedFirst).tag($0) }
                    }
                    .labelsHidden().fixedSize()
                }
                Picker("Show", selection: $show) {
                    Text("Usable").tag("current")
                    Text("With stale").tag("INCLUDE STALE")
                    Text("Everything").tag("INCLUDE ALL")
                }
                .pickerStyle(.segmented).labelsHidden().fixedSize()
                Spacer()
                Moment()
            }
            .controlSize(.small).padding(.horizontal, 12).padding(.bottom, 8)
            if let t = store.asOf {
                HStack {
                    Image(systemName: "clock.arrow.circlepath")
                    Text("What was known on \(t.formatted(date: .long, time: .shortened))")
                    Spacer()
                    Button("Back to Now") { store.asOf = nil }
                }
                .controlSize(.small).padding(.horizontal, 12).padding(.vertical, 5).background(Color.orange.opacity(0.14))
            }
            Divider()
            HSplitView {
                list.frame(minWidth: 340, maxWidth: .infinity, maxHeight: .infinity)
                if let id = store.claim {
                    ClaimDetail(id: id).id(id).frame(minWidth: 300, idealWidth: 380, maxWidth: 560, maxHeight: .infinity)
                }
            }
        }
        .task(id: "\(active) \(store.revision) \(search) \(kind) \(show) \(store.asOf?.description ?? "")") { await load() }
        .sheet(isPresented: $adding) { if decisions { NewDecision() } else { NewClaim() } }
    }

    @ViewBuilder private var list: some View {
        if let error {
            VStack { Problem(text: error); Spacer() }.padding(20)
        } else if loaded && claims.isEmpty {
            ContentUnavailableView {
                Label(store.asOf != nil && search.isEmpty ? "Nothing was known yet" : search.isEmpty ? "Nothing here yet" : "No matches", systemImage: decisions ? "signpost.right" : "text.quote")
            } description: {
                Text(notices.first?.capitalizedFirst ?? (store.asOf != nil ? "Choose a later time, or go back to now." : search.isEmpty ? "What agents remember appears here, and you can add to it." : "Nothing contains “\(search)”."))
            }
        } else {
            VStack(spacing: 0) {
                Grid(columns: ["id", decisions ? "decision" : "claim", "kind", "confidence", "state", "source", "evidence"], rows: rows,
                     selection: Binding(get: { claims.firstIndex { $0.id == store.claim }.map { [$0] } ?? [] },
                                        set: { store.choose(claim: $0.first.map { claims[$0].id }) }))
                Divider()
                Text(([claims.count == limit ? "The best \(limit) are shown. Search to narrow them down" : "\(claims.count) \(claims.count == 1 ? "row" : "rows")"] + notices).joined(separator: "  ·  "))
                    .font(.caption).foregroundStyle(.secondary).lineLimit(1)
                    .frame(maxWidth: .infinity, alignment: .leading).padding(.horizontal, 10).frame(height: 20)
            }
        }
    }

    private var rows: [[Value]] {
        claims.map { c in
            [.text(c.id), .text(c.title), .text(c.kind), .double(c.confidence), .text(c.state + (c.because.isEmpty ? "" : ": " + c.because)),
             .text(c.source), c.evidence.isEmpty ? .null : .text(c.evidence)]
        }
    }

    private func load() async {
        guard active else { return }
        var aql = "RECALL *", args: [Value] = []
        if !search.isEmpty { args.append(.text(search)); aql += " MATCHING $1" }
        aql += decisions ? " WHERE kind = \"decision\"" : kind.isEmpty ? " WHERE kind != \"decision\"" : " WHERE kind = \"\(kind)\""
        if show != "current" { aql += " " + show }
        if let t = store.asOf { aql += " AS OF \"\(t.formatted(.iso8601))\"" }
        do {
            let r = try await store.read(aql + " LIMIT \(limit)", args)
            guard !Task.isCancelled else { return }
            claims = r.records.map(Claim.init)
            notices = r.notices.map { $0.replacingOccurrences(of: "; INCLUDE ALL shows everything", with: "") }
            (error, loaded) = (nil, true)
        } catch { if !Task.isCancelled { self.error = error.localizedDescription } }
    }
}

/// Why a claim is believed, what depends on it, and what can be done with it.
struct ClaimDetail: View {
    var id: String
    @EnvironmentObject var store: Store
    @State private var claim: Claim?
    @State private var basis: [Claim] = []
    @State private var dependents: [Claim] = []
    @State private var history: [Row] = []
    @State private var error: String?
    @State private var revising = false
    @State private var withdrawing = false
    @State private var mapping = false

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 13) {
                HStack {
                    if let last = store.trail.last {
                        Button { store.back() } label: { Label("Back to \(last)", systemImage: "chevron.left") }.buttonStyle(.link)
                    }
                    Spacer()
                    if store.asOf == nil && !(basis.isEmpty && dependents.isEmpty) {
                        Button { mapping = true } label: { Label("Reasoning Map", systemImage: "point.3.filled.connected.trianglepath.dotted") }
                    }
                }
                if let error { Problem(text: error) }
                if let c = claim {
                    VStack(alignment: .leading, spacing: 8) {
                        HStack {
                            KindIcon(kind: c.kind)
                            Text("\(c.kind.capitalizedFirst) \(c.id)").font(.callout).foregroundStyle(.secondary)
                            Spacer()
                            StateBadge(state: c.state)
                        }
                        Text(c.title).font(.body.weight(.semibold)).textSelection(.enabled)
                        if !c.because.isEmpty { Text(c.because.capitalizedFirst).foregroundStyle(.secondary).textSelection(.enabled) }
                        Confidence(value: c.confidence)
                    }
                    actions(c)
                    if !c.source.isEmpty { part("Source") { Text(c.source).textSelection(.enabled) } }
                    if !c.evidence.isEmpty { part("Evidence") { Text(c.evidence).textSelection(.enabled) } }
                    if !c.note.isEmpty { part("Note") { Text(c.note).textSelection(.enabled) } }
                    part("Rests on") { tree(basis, empty: "Nothing. It was stated directly.") }
                    if store.asOf == nil { part("What rests on it") { tree(dependents, empty: "Nothing yet.") } }
                    part("History") {
                        ForEach(Array(history.enumerated()), id: \.offset) { _, h in
                            VStack(alignment: .leading, spacing: 1) {
                                Text("\(Self.done[h.text("change")] ?? h.text("change").capitalizedFirst) by \(h.text("agent"))")
                                Text("\(h.text("at").asDate) on \(h.text("branch"))" + (h.text("reason").isEmpty ? "" : ": \(h.text("reason"))"))
                                    .font(.caption).foregroundStyle(.secondary).textSelection(.enabled)
                            }
                        }
                    }
                }
            }
            .controlSize(.small).padding(12)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        .task(id: store.revision) { await load() }
        .sheet(isPresented: $mapping) { ReasonMap(id: id) }
        .sheet(isPresented: $revising) { if let claim { Revise(claim: claim) } }
        .sheet(isPresented: $withdrawing) { if let claim { Withdraw(claim: claim, dependents: dependents) } }
    }

    private static let done = ["remember": "Remembered", "revise": "Revised", "confirm": "Confirmed", "invalidate": "Withdrawn",
                               "validate": "Checked", "decide": "Decided", "merge": "Merged", "embed": "Embedded"]

    @ViewBuilder private func actions(_ c: Claim) -> some View {
        if store.canWrite && c.state != "invalidated" && store.asOf == nil {
            HStack {
                if c.state == "stale" {
                    Button("Still Holds") { Task { await store.change("VALIDATE \(c.id)") } }
                        .disabled(c.waitsFor != nil)
                        .buttonStyle(.borderedProminent).help("Record that it still follows from what it rests on, as that is now")
                }
                Button("Confirm") { Task { await store.change("CONFIRM \(c.id)") } }
                    .help("It proved right, so trust its source more")
                if !c.isDecision { Button("Revise…") { revising = true } }
                Button("Withdraw…") { withdrawing = true }
            }
        }
    }

    private func part<V: View>(_ title: String, @ViewBuilder _ content: () -> V) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(title.uppercased()).font(.caption.weight(.semibold)).foregroundStyle(.secondary)
            content()
        }
    }

    @ViewBuilder private func tree(_ steps: [Claim], empty: String) -> some View {
        if steps.isEmpty { Text(empty).foregroundStyle(.secondary) }
        ForEach(Array(steps.enumerated()), id: \.offset) { _, s in
            HStack(alignment: .top, spacing: 6) {
                KindIcon(kind: s.kind)
                VStack(alignment: .leading, spacing: 1) {
                    Text(s.title.shortTimes).lineLimit(3)
                    Text(s.id + (s.state == "active" || s.state == "unchanged" ? "" : " · " + s.state)).font(.caption)
                        .foregroundStyle(s.state == "active" || s.state == "unchanged" ? Color.secondary : .orange)
                }
            }
            .padding(.leading, CGFloat(min(s.depth, 8) - 1) * 16)
            .frame(maxWidth: .infinity, alignment: .leading).contentShape(Rectangle())
            .onTapGesture { if s.kind != "record" { store.show(claim: s) } }
            .accessibilityAddTraits(s.kind == "record" ? [] : .isButton)
        }
    }

    private func load() async {
        do {
            let then = store.asOf.map { " AS OF \"\($0.formatted(.iso8601))\"" } ?? ""
            let r = try await store.readAll("WHY \(id)\(then); IMPACT \(id); HISTORY \(id)")
            guard !Task.isCancelled, r.count == 3 else { return }
            let why = r[0].records.map(Claim.init)
            claim = why.first
            basis = Array(why.dropFirst())
            dependents = Array(r[1].records.map(Claim.init).dropFirst())
            history = r[2].records
            error = nil
            // WHY has no notes.
            if let note = try? await store.read("RECALL * WHERE id = \"\(id)\" INCLUDE ALL\(then)").records.first?.text("note") {
                claim?.note = note
            }
        } catch { if !Task.isCancelled { self.error = error.localizedDescription } }
    }
}

struct NewClaim: View {
    @EnvironmentObject var store: Store
    @State private var subject = ""
    @State private var attribute = ""
    @State private var value = LooseValue()
    @State private var many = false
    @State private var kind = "OBSERVATION"
    @State private var evidence = ""
    @State private var source = ""
    @State private var setsConfidence = false
    @State private var confidence = 0.8
    @State private var premises = Set<String>()
    @State private var note = ""

    var body: some View {
        Sheet(title: "New Claim", action: "Remember",
              ready: !subject.isEmpty && !attribute.isEmpty && value.ready && (kind != "FACT" || !evidence.isEmpty) && (kind != "INFERENCE" || !premises.isEmpty),
              save: save) {
            Section {
                TextField("Subject", text: $subject, prompt: hint("such as acme"))
                TextField("Attribute", text: $attribute, prompt: hint("such as revenue"))
                LooseValueField(value: $value)
                Toggle("Can have several values at once", isOn: $many)
            } footer: { Text("If it can have only one value, claims that differ are shown as conflicts.").font(.caption).foregroundStyle(.secondary) }
            Section {
                Picker("Kind", selection: $kind) {
                    Text("Observation").tag("OBSERVATION")
                    Text("Fact, with evidence").tag("FACT")
                    Text("Hypothesis").tag("HYPOTHESIS")
                    Text("Inference from other claims").tag("INFERENCE")
                }
                if kind == "INFERENCE" { ClaimPicker(title: "Rests on", chosen: $premises) }
                TextField("Evidence", text: $evidence, prompt: hint(kind == "FACT" ? "Required: a quotation or a link" : "Optional"), axis: .vertical)
                TextField("Source", text: $source, prompt: hint("You, unless given"))
                Toggle("Set the confidence", isOn: $setsConfidence)
                if setsConfidence {
                    LabeledContent("Confidence") {
                        Slider(value: $confidence, in: 0...1)
                        Text(confidence, format: .percent.precision(.fractionLength(0))).monospacedDigit().frame(width: 44, alignment: .trailing)
                    }
                }
                TextField("Note", text: $note, prompt: hint("Optional"), axis: .vertical)
            }
        }
    }

    private func save() async throws -> Bool {
        var args = [try value.value()]
        func add(_ v: Value) -> String { args.append(v); return "$\(args.count)" }
        var aql = "REMEMBER \(AQL.name(subject)).\(AQL.name(attribute)) \(many ? "HAS" : "=") $1 AS \(kind)"
        if setsConfidence { aql += " CONFIDENCE " + add(.double((confidence * 100).rounded() / 100)) }
        if !source.isEmpty { aql += " SOURCE " + add(.text(source)) }
        if !evidence.isEmpty { aql += " EVIDENCE " + add(.text(evidence)) }
        if kind == "INFERENCE" { aql += " DERIVED FROM " + premises.sorted().joined(separator: ", ") }
        if !note.isEmpty { aql += " NOTE " + add(.text(note)) }
        return await store.change(aql, args)
    }
}

struct NewDecision: View {
    @EnvironmentObject var store: Store
    @State private var what = ""
    @State private var because = Set<String>()
    @State private var note = ""

    var body: some View {
        Sheet(title: "Record a Decision", action: "Record", ready: !what.isEmpty && !because.isEmpty) {
            await store.change("DECIDE $1 BECAUSE \(because.sorted().joined(separator: ", "))" + (note.isEmpty ? "" : " NOTE $2"),
                               [.text(what)] + (note.isEmpty ? [] : [.text(note)]))
        } content: {
            TextField("Decision", text: $what, prompt: hint("such as Enter the Acme market"), axis: .vertical)
            ClaimPicker(title: "Because", chosen: $because)
            TextField("Note", text: $note, prompt: hint("Optional"), axis: .vertical)
        }
    }
}

/// Chooses claims that can support others.
struct ClaimPicker: View {
    var title: String
    @Binding var chosen: Set<String>
    @EnvironmentObject var store: Store
    @State private var claims: [Claim] = []
    @State private var search = ""

    var body: some View {
        VStack(alignment: .leading) {
            HStack {
                Text(title)
                Spacer()
                TextField("Search", text: $search, prompt: hint("Search words")).labelsHidden().textFieldStyle(.roundedBorder).frame(width: 180)
            }
            List(claims) { c in
                Toggle(isOn: Binding(get: { chosen.contains(c.id) }, set: { if $0 { chosen.insert(c.id) } else { chosen.remove(c.id) } })) {
                    (Text("\(c.title)  ") + Text(c.id).foregroundStyle(.secondary)).lineLimit(1)
                }
            }
            .listStyle(.bordered).frame(height: 150)
            Text(chosen.isEmpty ? "Choose at least one claim." : "Chosen: " + chosen.sorted().joined(separator: ", "))
                .font(.caption).foregroundStyle(.secondary)
        }
        .task(id: search) {
            // Wait for a pause in typing.
            if !search.isEmpty { try? await Task.sleep(nanoseconds: 250_000_000) }
            guard !Task.isCancelled, let r = try? await store.read("RECALL *\(search.isEmpty ? "" : " MATCHING $1") LIMIT 100", search.isEmpty ? [] : [.text(search)]),
                  !Task.isCancelled else { return }
            claims = r.records.map(Claim.init)
        }
    }
}

struct Revise: View {
    var claim: Claim
    @EnvironmentObject var store: Store
    @State private var value: LooseValue
    @State private var reason = ""

    init(claim: Claim) {
        self.claim = claim
        _value = State(initialValue: LooseValue(literal: claim.parts?.value ?? ""))
    }

    var body: some View {
        Sheet(title: "Revise \(claim.id)", action: "Revise", ready: value.ready) {
            await store.change("REVISE \(claim.id) TO $1" + (reason.isEmpty ? "" : " BECAUSE $2"),
                               [try value.value()] + (reason.isEmpty ? [] : [.text(reason)]))
        } content: {
            Section { LooseValueField(value: $value); TextField("Reason", text: $reason, prompt: hint("Optional"), axis: .vertical) }
            footer: { Text("Whatever rests on this claim becomes stale until someone checks it.").font(.caption).foregroundStyle(.secondary) }
        }
    }
}

struct Withdraw: View {
    var claim: Claim
    /// Nil if not known.
    var dependents: [Claim]?
    @EnvironmentObject var store: Store
    @State private var wrong = false
    @State private var reason = ""

    var body: some View {
        Sheet(title: "Withdraw \(claim.id)", action: "Withdraw") {
            await store.change("INVALIDATE \(claim.id)\(wrong ? " AS WRONG" : "")" + (reason.isEmpty ? "" : " BECAUSE $1"),
                               reason.isEmpty ? [] : [.text(reason)])
        } content: {
            Section {
                Text(claim.title)
                Toggle("It was wrong, so trust its source less", isOn: $wrong)
                TextField("Reason", text: $reason, prompt: hint("Optional"), axis: .vertical)
            } footer: {
                Text(dependents == nil ? "Whatever rests on it becomes stale. Its history is kept." : dependents!.isEmpty ? "Nothing rests on it. Its history is kept."
                     : "\(dependents!.count == 1 ? "1 claim rests" : "\(dependents!.count) claims rest") on it and will become stale. Its history is kept.")
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
    }
}

/// Chooses the moment to look back to.
struct Moment: View {
    @EnvironmentObject var store: Store
    @State private var choosing = false
    @State private var date = Date()
    var body: some View {
        Button { date = store.asOf ?? Date(); choosing = true } label: { Label("Look Back…", systemImage: "clock.arrow.circlepath") }
            .help("Show what was known at an earlier time")
            .popover(isPresented: $choosing) {
                VStack(alignment: .leading, spacing: 12) {
                    Text("Show what was known on").font(.headline)
                    DatePicker("Moment", selection: $date, in: ...Date()).labelsHidden()
                    HStack {
                        Button("An Hour Ago") { set(Date(timeIntervalSinceNow: -3600)) }
                        Button("Yesterday") { set(Date(timeIntervalSinceNow: -86400)) }
                        Button("A Week Ago") { set(Date(timeIntervalSinceNow: -7 * 86400)) }
                    }
                    HStack {
                        Spacer()
                        if store.asOf != nil { Button("Now") { set(nil) } }
                        Button("Show") { set(date) }.keyboardShortcut(.defaultAction)
                    }
                }
                .padding(16)
            }
    }
    private func set(_ d: Date?) { (store.asOf, choosing) = (d, false) }
}
