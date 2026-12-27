import SwiftUI

struct Relations: View {
    @EnvironmentObject var store: Store
    @Environment(\.tabActive) private var active
    @State private var entities: [Row] = []
    @State private var notices: [String] = []
    @State private var edges: [Edge] = []
    @State private var search = ""
    @State private var depth = 2
    @State private var direction = "BOTH"
    @State private var error: String?
    @State private var loaded = false
    @State private var connecting = false
    private let limit = 80

    var body: some View {
        VStack(spacing: 0) {
            PageHeader(title: "Relations", subtitle: "How things are connected. Relations are the same on every branch.") {
                Button { connecting = true } label: { Label("Connect…", systemImage: "plus") }
            }
            Divider()
            if let error { Problem(text: error).padding(20); Spacer() } else if loaded && entities.isEmpty {
                ContentUnavailableView("No relations yet", systemImage: "point.3.connected.trianglepath.dotted",
                                       description: Text("Connect two things to see them here, such as a supplier and its customer."))
            } else {
                HSplitView {
                    VStack(spacing: 0) {
                        TextField("Find", text: $search, prompt: hint("Find")).textFieldStyle(.roundedBorder).padding(10)
                        List(selection: $store.centre) {
                            ForEach(found, id: \.self) { Text($0).lineLimit(1).tag($0) }
                            ForEach(notices, id: \.self) { Text($0.capitalizedFirst).font(.caption).foregroundStyle(.secondary) }
                        }
                    }
                    .frame(minWidth: 150, idealWidth: 190, maxWidth: 280)
                    VStack(spacing: 0) {
                        HStack {
                            Picker("Follow", selection: $direction) {
                                Text("Both ways").tag("BOTH"); Text("Outgoing").tag("OUTGOING"); Text("Incoming").tag("INCOMING")
                            }
                            .pickerStyle(.segmented).labelsHidden().fixedSize()
                            Stepper("Depth \(depth)", value: $depth, in: 1...5)
                            Spacer()
                            if edges.count == limit { Text("Nearest \(limit) shown").font(.caption).foregroundStyle(.secondary) }
                        }
                        .padding(10)
                        if let centre = store.centre {
                            GraphView(centre: centre, edges: edges, choose: { store.centre = $0 }, disconnect: disconnect)
                        }
                    }
                    .frame(minWidth: 360, maxWidth: .infinity, maxHeight: .infinity)
                }
            }
        }
        .task(id: "\(active) \(store.revision)") { if active { await loadEntities() } }
        .task(id: "\(active) \(store.revision) \(store.centre ?? "") \(depth) \(direction)") { await trace() }
        .sheet(isPresented: $connecting) { Connect(from: store.centre ?? "") }
    }

    private var found: [String] {
        let all = entities.map { $0.text("entity") }
        return search.isEmpty ? all : all.filter { $0.localizedCaseInsensitiveContains(search) }
    }

    private func loadEntities() async {
        do {
            let r = try await store.read("INSPECT ENTITIES")
            guard !Task.isCancelled else { return }
            (entities, notices, error, loaded) = (r.records, r.notices, nil, true)
            if store.centre == nil { store.centre = entities.first?.text("entity") }
        } catch { if !Task.isCancelled { self.error = error.localizedDescription } }
    }

    private func trace() async {
        guard active, let centre = store.centre else { return }
        do {
            let r = try await store.read("TRACE FROM \(AQL.name(centre)) \(direction) DEPTH \(depth) LIMIT \(limit)")
            if !Task.isCancelled { edges = r.records.map(Edge.init) }
        } catch { if !Task.isCancelled { self.error = error.localizedDescription } }
    }

    private func disconnect(_ e: Edge) {
        Task { await store.change("DISCONNECT \(AQL.name(e.from)) FROM \(AQL.name(e.to)) AS \(AQL.name(e.relation))") }
    }
}

/// What can be reached from one entity, in rings by distance. Each entity is joined by
/// the relation that led to it, so there may be others between those shown.
struct GraphView: View {
    var centre: String
    var edges: [Edge]
    var choose: (String) -> Void
    var disconnect: (Edge) -> Void
    @State private var scale: CGFloat = 1
    @GestureState private var pinch: CGFloat = 1

    var body: some View {
        GeometryReader { g in
            let layout = Self.layout(centre, edges)
            let rings = max(edges.map(\.depth).max() ?? 1, 1)
            // Room for the labels of the fullest ring.
            let fullest = (1...rings).map { d in edges.filter { $0.depth == d }.count * 104 / d }.max() ?? 0
            let ring = max(130, CGFloat(fullest) / (2 * .pi), (min(g.size.width, g.size.height) / 2 - 60) / CGFloat(rings)) * scale * pinch
            let side = CGSize(width: max(g.size.width, 2 * ring * CGFloat(rings) + 180), height: max(g.size.height, 2 * ring * CGFloat(rings) + 90))
            let at = { (name: String) -> CGPoint in
                let p = layout[name] ?? .zero
                return CGPoint(x: side.width / 2 + p.x * ring, y: side.height / 2 + p.y * ring)
            }
            ScrollViewReader { reader in
                ScrollView([.horizontal, .vertical]) {
                    ZStack {
                        Canvas { c, _ in
                            for e in edges { draw(e, from: at(e.from), to: at(e.to), in: &c) }
                        }
                        ForEach(edges) { e in
                            let a = at(e.from), b = at(e.to)
                            Text(e.relation).font(.caption2).foregroundStyle(.secondary).lineLimit(1)
                                .padding(.horizontal, 4).background(Color(nsColor: .textBackgroundColor))
                                .position(x: (a.x + b.x) / 2, y: (a.y + b.y) / 2)
                                .help("\(e.from) \(e.relation) \(e.to), weight \(Value.double(e.weight).display)")
                                .contextMenu { Button("Remove This Relation") { disconnect(e) } }
                        }
                        ForEach(edges) { e in node(e.entity).position(at(e.entity)) }
                        node(centre).position(at(centre)).id("centre")
                    }
                    .frame(width: side.width, height: side.height)
                }
                .onChange(of: centre) { reader.scrollTo("centre", anchor: .center) }
            }
            .gesture(MagnifyGesture().updating($pinch) { v, s, _ in s = v.magnification }.onEnded { scale = min(max(scale * $0.magnification, 0.4), 3) })
        }
        .background(Color(nsColor: .textBackgroundColor))
    }

    private func node(_ name: String) -> some View {
        let main = name == centre
        return Button { choose(name) } label: {
            Text(name).font(main ? .callout.weight(.semibold) : .callout).lineLimit(1).truncationMode(.middle)
                .foregroundStyle(main ? Color.white : .primary)
                .padding(.horizontal, 10).padding(.vertical, 5)
                .frame(maxWidth: 130)
                .fixedSize(horizontal: true, vertical: true)
                .background(main ? Color.accentColor : Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
                .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(main ? Color.clear : Color.accentColor.opacity(0.5)))
        }
        .buttonStyle(.plain)
        .help(main ? name : "Centre on \(name)")
    }

    private func draw(_ e: Edge, from a: CGPoint, to b: CGPoint, in c: inout GraphicsContext) {
        let dx = b.x - a.x, dy = b.y - a.y, length = max(hypot(dx, dy), 1)
        var line = Path()
        line.move(to: a); line.addLine(to: b)
        let colour = Color.secondary.opacity(0.35 + 0.4 * min(max(e.weight, 0), 1))
        c.stroke(line, with: .color(colour), lineWidth: 0.8 + 1.4 * min(max(e.weight, 0), 1))
        // The arrow head is three quarters along, clear of the label and the name.
        let tip = CGPoint(x: a.x + dx * 0.76, y: a.y + dy * 0.76), ux = dx / length, uy = dy / length
        var head = Path()
        head.move(to: tip)
        head.addLine(to: CGPoint(x: tip.x - 9 * ux + 4 * uy, y: tip.y - 9 * uy - 4 * ux))
        head.addLine(to: CGPoint(x: tip.x - 9 * ux - 4 * uy, y: tip.y - 9 * uy + 4 * ux))
        head.closeSubpath()
        c.fill(head, with: .color(.secondary))
    }

    /// Positions in units of a ring. Each branch gets an angle in proportion to how much
    /// hangs from it, so that lines do not cross.
    static func layout(_ centre: String, _ edges: [Edge]) -> [String: CGPoint] {
        let children = Dictionary(grouping: edges, by: \.parent)
        var leaves: [String: Double] = [:]
        // The farthest come last, so their totals are ready before their parents need them.
        for e in edges.reversed() { leaves[e.entity] = max(1, children[e.entity]?.reduce(0) { $0 + (leaves[$1.entity] ?? 1) } ?? 1) }
        var out = [centre: CGPoint.zero]
        func place(_ name: String, _ start: Double, _ span: Double) {
            let below = children[name] ?? [], total = below.reduce(0) { $0 + (leaves[$1.entity] ?? 1) }
            var angle = start
            for e in below where out[e.entity] == nil {
                let share = span * (leaves[e.entity] ?? 1) / total, middle = angle + share / 2
                out[e.entity] = CGPoint(x: cos(middle) * Double(e.depth), y: sin(middle) * Double(e.depth))
                place(e.entity, angle, share)
                angle += share
            }
        }
        place(centre, -.pi / 2, 2 * .pi)
        return out
    }
}

struct Connect: View {
    @State var from: String
    @EnvironmentObject var store: Store
    @State private var to = ""
    @State private var relation = ""
    @State private var weight = 1.0

    var body: some View {
        Sheet(title: "Connect", action: "Connect", ready: !from.isEmpty && !to.isEmpty && !relation.isEmpty) {
            await store.change("CONNECT \(AQL.name(from)) TO \(AQL.name(to)) AS \(AQL.name(relation)) WEIGHT \(String(format: "%.2f", locale: nil, weight))")
        } content: {
            TextField("From", text: $from, prompt: hint("such as acme"))
            TextField("Relation", text: $relation, prompt: hint("such as supplies"))
            TextField("To", text: $to, prompt: hint("such as globex"))
            LabeledContent("Weight") {
                Slider(value: $weight, in: 0.05...1)
                Text(weight, format: .number.precision(.fractionLength(2))).monospacedDigit().frame(width: 40, alignment: .trailing)
            }
        }
    }
}
