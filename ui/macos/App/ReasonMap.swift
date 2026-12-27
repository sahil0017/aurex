import SwiftUI

/// What a claim rests on, to its left, and what rests on it, to its right.
struct ReasonMap: View {
    @State var id: String
    @EnvironmentObject var store: Store
    @Environment(\.dismiss) private var dismiss
    @State private var map = Layout()
    @State private var error: String?

    var body: some View {
        VStack(spacing: 0) {
            HStack {
                Text("Reasoning around \(id)").font(.title3.weight(.semibold))
                Text("Click a claim to centre on it").font(.callout).foregroundStyle(.secondary)
                Spacer()
                Button("Open \(id)") { if let c = map.centre { store.show(claim: c) }; dismiss() }
                Button("Done") { dismiss() }.keyboardShortcut(.defaultAction)
            }
            .padding(16)
            Divider()
            if let error { Problem(text: error).padding(20); Spacer() } else {
                GeometryReader { g in
                    let size = CGSize(width: max(g.size.width, map.size.width), height: max(g.size.height, map.size.height))
                    let shift = CGSize(width: (size.width - map.size.width) / 2, height: (size.height - map.size.height) / 2)
                    ScrollView([.horizontal, .vertical]) {
                        ZStack {
                            Canvas { c, _ in
                                for l in map.links {
                                    guard let a = map.at[l.from], let b = map.at[l.to] else { continue }
                                    let start = CGPoint(x: a.x + Layout.box.width / 2 + shift.width, y: a.y + shift.height)
                                    let end = CGPoint(x: b.x - Layout.box.width / 2 + shift.width, y: b.y + shift.height), bend = (end.x - start.x) / 2
                                    var p = Path()
                                    p.move(to: start)
                                    p.addCurve(to: end, control1: CGPoint(x: start.x + bend, y: start.y), control2: CGPoint(x: end.x - bend, y: end.y))
                                    c.stroke(p, with: .color(.secondary.opacity(0.6)), lineWidth: 1.5)
                                    var head = Path()
                                    head.move(to: end)
                                    head.addLine(to: CGPoint(x: end.x - 8, y: end.y - 4))
                                    head.addLine(to: CGPoint(x: end.x - 8, y: end.y + 4))
                                    head.closeSubpath()
                                    c.fill(head, with: .color(.secondary))
                                }
                            }
                            ForEach(map.nodes) { n in
                                if let p = map.at[n.id] { box(n).position(x: p.x + shift.width, y: p.y + shift.height) }
                            }
                        }
                        .frame(width: size.width, height: size.height)
                    }
                }
                .background(Color(nsColor: .textBackgroundColor))
            }
        }
        .frame(minWidth: 860, idealWidth: 980, minHeight: 460, idealHeight: 580)
        .task(id: "\(id) \(store.revision)") {
            do {
                let r = try await store.readAll("WHY \(id); IMPACT \(id)")
                if !Task.isCancelled, r.count == 2 { (map, error) = (Layout(why: r[0].records.map(Claim.init), impact: r[1].records.map(Claim.init)), nil) }
            } catch { if !Task.isCancelled { self.error = error.localizedDescription } }
        }
    }

    private func box(_ c: Claim) -> some View {
        let main = c.id == id, trouble = !["active", "unchanged"].contains(c.state)
        return Button { if c.kind != "record" { id = c.id } } label: {
            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 4) {
                    KindIcon(kind: c.kind)
                    Text(c.id).font(.caption).foregroundStyle(.secondary)
                    Spacer(minLength: 0)
                    if trouble { StateBadge(state: c.state) }
                }
                Text(c.title.shortTimes).font(.callout).lineLimit(2).multilineTextAlignment(.leading)
                Spacer(minLength: 0)
            }
            .padding(8).frame(width: Layout.box.width, height: Layout.box.height, alignment: .topLeading)
            .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
            .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(main ? Color.accentColor : trouble ? StateBadge.colour(c.state) : Color.gray.opacity(0.4), lineWidth: main ? 2.5 : 1))
        }
        .buttonStyle(.plain).help(c.title.shortTimes + (c.because.isEmpty ? "" : "\n" + c.because))
    }

    struct Link: Hashable { var from, to: String }

    struct Layout {
        static let box = CGSize(width: 210, height: 74)
        var nodes: [Claim] = []
        var links = Set<Link>()
        var at: [String: CGPoint] = [:]
        var size = CGSize.zero
        var centre: Claim?

        init() {}

        /// Both lists come depth first, so a claim's parent is the last one a step nearer.
        init(why: [Claim], impact: [Claim]) {
            guard let c = why.first else { return }
            centre = c
            var column = [c.id: 0], order = [c]
            func add(_ steps: [Claim], _ side: Int) {
                var path = [c.id]
                for s in steps.dropFirst() where s.depth > 0 && s.depth <= path.count {
                    path = Array(path[..<s.depth]) + [s.id]
                    let parent = path[s.depth - 1]
                    links.insert(side < 0 ? Link(from: s.id, to: parent) : Link(from: parent, to: s.id))
                    if let had = column[s.id] {
                        // Reached twice: keep it beyond everything it is linked to.
                        if had * side < s.depth && had != 0 { column[s.id] = side * s.depth }
                    } else {
                        column[s.id] = side * s.depth
                        order.append(s)
                    }
                }
            }
            add(why, -1)
            add(impact, 1)
            nodes = order
            let first = column.values.min() ?? 0, columns = Dictionary(grouping: order) { column[$0.id]! }
            let tallest = columns.values.map(\.count).max() ?? 1
            let step = CGSize(width: Self.box.width + 70, height: Self.box.height + 22)
            size = CGSize(width: CGFloat(columns.count) * step.width + 20, height: CGFloat(tallest) * step.height + 40)
            for (x, claims) in columns {
                for (i, n) in claims.enumerated() {
                    at[n.id] = CGPoint(x: (CGFloat(x - first) + 0.5) * step.width + 10,
                                       y: size.height / 2 + (CGFloat(i) - CGFloat(claims.count - 1) / 2) * step.height)
                }
            }
        }
    }
}
