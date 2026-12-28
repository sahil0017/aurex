import SwiftUI

struct Tasks: View {
    @EnvironmentObject var store: Store
    @State private var tasks: [WorkItem] = []
    @State private var error: String?
    @State private var assigning = false
    @State private var registering = false

    var body: some View {
        VStack(spacing: 0) {
            PageHeader(title: "Tasks and Agents", subtitle: "Work that agents can put down and take up again") {
                Button("Add Agent…") { registering = true }
                Button { assigning = true } label: { Label("Assign Task…", systemImage: "plus") }
            }
            Divider()
            ScrollView {
                VStack(alignment: .leading, spacing: 22) {
                    if let error { Problem(text: error) }
                    GroupBox("Tasks") {
                        VStack(alignment: .leading, spacing: 0) {
                            if tasks.isEmpty { Text("No tasks yet.").foregroundStyle(.secondary).padding(.vertical, 4) }
                            ForEach(tasks) { t in
                                VStack(alignment: .leading, spacing: 3) {
                                    HStack {
                                        Text(t.title).fontWeight(.medium)
                                        Spacer()
                                        Text(t.agent).foregroundStyle(.secondary)
                                        StateBadge(state: t.state)
                                    }
                                    Text("\(t.id) · \(t.resumed == 0 ? "not started" : t.resumed == 1 ? "taken up once" : "taken up \(t.resumed) times")")
                                        .font(.caption).foregroundStyle(.secondary)
                                    if !t.result.isEmpty { Text("Result: \(t.result)").textSelection(.enabled) } else if !t.checkpoint.isEmpty {
                                        Text("Last checkpoint: \(t.checkpoint)").foregroundStyle(.secondary).textSelection(.enabled)
                                    }
                                }
                                .padding(.vertical, 8)
                                if t.id != tasks.last?.id { Divider() }
                            }
                        }
                        .frame(maxWidth: .infinity, alignment: .leading).padding(8)
                    }
                    GroupBox("Agents") {
                        VStack(alignment: .leading, spacing: 0) {
                            ForEach(store.agents) { a in
                                HStack {
                                    Image(systemName: a.sandboxed ? "lock.shield" : "person").frame(width: 20).foregroundStyle(.secondary)
                                    Text(a.name).fontWeight(.medium)
                                    if a.sandboxed { Text("sandboxed").font(.caption).foregroundStyle(.secondary).help("Can write only to branches it created") }
                                    Spacer()
                                    Text("Trust \(a.trust, format: .number.precision(.fractionLength(2)))").foregroundStyle(.secondary).monospacedDigit()
                                        .help("Learned from claims confirmed and found wrong. It scales the confidence of what the agent says.")
                                    if a.name == store.agent { Text("You").font(.caption).frame(width: 60) } else {
                                        Button("Act As") { Task { await store.use(agent: a.name) } }.frame(width: 60)
                                    }
                                }
                                .padding(.vertical, 6)
                                if a.id != store.agents.last?.id { Divider() }
                            }
                        }
                        .padding(8)
                    }
                }
                .padding(20).frame(maxWidth: 900).frame(maxWidth: .infinity, alignment: .leading)
            }
        }
        .task(id: store.revision) {
            do {
                let r = try await store.read("INSPECT TASKS")
                if !Task.isCancelled { (tasks, error) = (r.records.map(WorkItem.init), nil) }
            } catch { if !Task.isCancelled { self.error = error.localizedDescription } }
        }
        .sheet(isPresented: $assigning) { AssignTask() }
        .sheet(isPresented: $registering) { NewAgent() }
    }
}

struct AssignTask: View {
    @EnvironmentObject var store: Store
    @State private var title = ""
    @State private var agent = ""
    var body: some View {
        Sheet(title: "Assign a Task", action: "Assign", ready: !title.isEmpty && !agent.isEmpty) {
            await store.change("ASSIGN TASK $1 TO \(AQL.name(agent))", [.text(title)])
        } content: {
            TextField("Task", text: $title, prompt: hint("such as Review churn in the west"), axis: .vertical)
            Picker("Agent", selection: $agent) {
                Text("Choose").tag("")
                ForEach(store.agents) { Text($0.name).tag($0.name) }
            }
        }
    }
}

struct NewAgent: View {
    @EnvironmentObject var store: Store
    @State private var name = ""
    @State private var sandboxed = true
    var body: some View {
        Sheet(title: "Add an Agent", action: "Add", ready: !name.isEmpty) {
            await store.change("REGISTER AGENT \(AQL.name(name))\(sandboxed ? " SANDBOXED" : "")")
        } content: {
            Section {
                TextField("Name", text: $name, prompt: hint("such as scout"))
                Toggle("Sandboxed", isOn: $sandboxed)
            } footer: {
                Text("A sandboxed agent can write only to branches it created, so its work reaches the main branch only when someone merges it.")
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
    }
}

struct Branches: View {
    @EnvironmentObject var store: Store
    @State private var creating = false
    @State private var merging: Branch?
    @State private var discarding: Branch?
    @State private var showsClosed = false

    var body: some View {
        VStack(spacing: 0) {
            PageHeader(title: "Branches", subtitle: "Separate lines of thought, which can be merged or dropped") {
                Toggle("Show closed", isOn: $showsClosed)
                Button { creating = true } label: { Label("New Branch…", systemImage: "plus") }
            }
            Divider()
            List(store.branches.filter { showsClosed || $0.isOpen }) { b in
                HStack(spacing: 10) {
                    Image(systemName: "arrow.triangle.branch").foregroundStyle(.secondary)
                    VStack(alignment: .leading, spacing: 2) {
                        HStack {
                            Text(b.name).fontWeight(.medium)
                            if b.name == store.branch { Text("current").font(.caption).foregroundStyle(.secondary) }
                        }
                        Text(b.parent.isEmpty ? "The main line of knowledge" : "From \(b.parent) by \(b.creator), \(b.created.asDate)")
                            .font(.caption).foregroundStyle(.secondary)
                    }
                    Spacer()
                    StateBadge(state: b.state)
                    if b.name != store.branch { Button(b.isOpen ? "Switch" : "Look") { Task { await store.use(branch: b.name) } } }
                    if b.isOpen && !b.parent.isEmpty {
                        Button("Merge…") { merging = b }
                        Button("Discard…") { discarding = b }
                    }
                }
                .padding(.vertical, 5)
            }
            .listStyle(.inset)
        }
        .sheet(isPresented: $creating) { NewBranch() }
        .sheet(item: $merging) { MergeBranch(branch: $0) }
        .confirmationDialog("Discard the branch \(discarding?.name ?? "")?", isPresented: Binding(get: { discarding != nil }, set: { if !$0 { discarding = nil } }), presenting: discarding) { b in
            Button("Discard", role: .destructive) {
                Task { if await store.change("DISCARD BRANCH \(AQL.name(b.name))") { await store.followPages() } }
            }
        } message: { _ in Text("Its claims will not be merged. It can still be read, but not changed or reopened.") }
    }
}

struct NewBranch: View {
    @EnvironmentObject var store: Store
    @State private var name = ""
    var body: some View {
        Sheet(title: "New Branch", action: "Create", ready: !name.isEmpty) {
            let ok = await store.change("BRANCH \(AQL.name(name))")
            if ok { await store.followPages() }
            return ok
        } content: {
            Section { TextField("Name", text: $name, prompt: hint("such as what-if")) } footer: {
                Text("It starts from \(store.branch), and you will switch to it.").font(.caption).foregroundStyle(.secondary)
            }
        }
    }
}

struct MergeBranch: View {
    var branch: Branch
    @EnvironmentObject var store: Store
    @State private var claims: [Claim] = []
    @State private var conflicts: [String] = []
    @State private var message = ""
    @State private var prefer = ""
    @State private var loaded = false

    var body: some View {
        Sheet(title: "Merge \(branch.name) into \(branch.parent)", action: "Merge", ready: loaded && (conflicts.isEmpty || !prefer.isEmpty), width: 560) {
            let ok = await store.change("MERGE \(AQL.name(branch.name))" + (prefer.isEmpty ? "" : " PREFER \(prefer)"))
            if ok { await store.followPages() }
            return ok
        } content: {
            Section(message.capitalizedFirst) {
                ForEach(claims.prefix(30)) { ClaimRow(claim: $0) }
                if claims.count > 30 { Text("And \(claims.count - 30) more").foregroundStyle(.secondary) }
            }
            if !conflicts.isEmpty {
                Section("Conflicts") {
                    ForEach(conflicts, id: \.self) { Label($0.capitalizedFirst, systemImage: "exclamationmark.triangle").foregroundStyle(.orange) }
                    Picker("Where they conflict, keep", selection: $prefer) {
                        Text("Choose").tag("")
                        Text(branch.name).tag("BRANCH")
                        Text(branch.parent).tag("TARGET")
                    }
                }
            }
        }
        .task {
            do {
                let r = try await store.read("INSPECT MERGE \(AQL.name(branch.name))")
                (claims, conflicts, message, loaded) = (r.records.map(Claim.init), r.notices, r.message, true)
            } catch { store.problem = error.localizedDescription }
        }
    }
}

struct Health: View {
    @EnvironmentObject var store: Store
    @State private var check: String?
    @State private var failed = false
    @State private var checking = false
    @State private var sources = ResultSet(json: [:])
    @State private var routes = ResultSet(json: [:])
    @State private var advice: ResultSet?

    var body: some View {
        VStack(spacing: 0) {
            PageHeader(title: "Health", subtitle: store.sharesServer ? "Another program is sharing this database, and the app is connected to it" : "The app is sharing this database, so shells and agents can connect while it is open") {
                Button(checking ? "Checking…" : "Verify Storage") { Task { await verify() } }.disabled(checking)
            }
            Divider()
            VStack(alignment: .leading, spacing: 16) {
                if let check {
                    if failed { Problem(text: check) } else { Label(check.capitalizedFirst, systemImage: "checkmark.circle.fill").foregroundStyle(.green) }
                }
                Text("Sources").font(.headline)
                Grid(columns: sources.columns, rows: sources.rows).frame(minHeight: 100)
                Text("How queries were answered").font(.headline)
                Text((routes.message + ". " + (routes.notices.first ?? "").capitalizedFirst).capitalizedFirst).font(.callout).foregroundStyle(.secondary)
                Grid(columns: routes.columns, rows: routes.rows).frame(minHeight: 100)
                if let advice {
                    Text("Indexes that would have helped").font(.headline)
                    if advice.rows.isEmpty { Text(advice.message.capitalizedFirst + ".").font(.callout).foregroundStyle(.secondary) } else { Advice(records: advice.records) }
                }
            }
            .padding(20)
        }
        .task(id: store.revision) {
            guard let r = try? await store.readAll("INSPECT SOURCES; INSPECT ROUTER"), r.count == 2, !Task.isCancelled else { return }
            (sources, routes) = (r[0], r[1])
            // Asked for by itself, as an agent may not be allowed to, or a server too old.
            let a = try? await store.read("INSPECT ADVICE")
            if !Task.isCancelled { advice = a }
        }
    }

    private func verify() async {
        checking = true
        defer { checking = false }
        do { (check, failed) = (try await store.read("INSPECT DATABASE").message, false) } catch {
            (check, failed) = (error.localizedDescription, true)
        }
    }
}

/// The indexes INSPECT ADVICE lists, best first, each to be opened as a query and run from there.
struct Advice: View {
    @EnvironmentObject var store: Store
    var records: [Row]

    var body: some View {
        ScrollView {
            LazyVStack(alignment: .leading, spacing: 8) {
                ForEach(Array(records.enumerated()), id: \.offset) { _, r in
                    HStack {
                        VStack(alignment: .leading, spacing: 2) {
                            Text(r.text("index")).font(.system(size: 11.5, design: .monospaced)).lineLimit(2).textSelection(.enabled)
                            Text("\(r.int("reads")) \(r.int("reads") == 1 ? "read" : "reads") went through \(r.int("records read")) records to keep \(r.int("records kept"))")
                                .font(.callout).foregroundStyle(.secondary)
                        }
                        Spacer()
                        Button("Open Statement") { store.newQuery(r.text("index") + ";") }.controlSize(.small)
                    }
                }
            }
        }
        .frame(minHeight: 44, maxHeight: records.count > 2 ? 130 : 44 * CGFloat(records.count))
    }
}
