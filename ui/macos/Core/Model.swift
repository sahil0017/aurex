import Foundation

struct Field: Identifiable, Hashable {
    var name: String
    var type: String
    var primaryKey = false
    var notNull = false
    var references = ""
    var onRemove = ""
    var id: String { name }

    /// Reads "customer: INT NOT NULL REFERENCES customers ON REMOVE CASCADE".
    init(parsing text: String) {
        var (name, rest) = AQL.takeName(text[...])
        self.name = name
        rest = rest.drop { $0 == ":" || $0 == " " }
        type = String(rest.prefix { $0 != " " })
        rest = rest.dropFirst(type.count)
        if let at = rest.range(of: " REFERENCES ", options: .backwards) {
            let options = rest[..<at.lowerBound]
            (references, rest) = AQL.takeName(rest[at.upperBound...])
            if let on = rest.range(of: "ON REMOVE ") { onRemove = String(rest[on.upperBound...]) }
            rest = options
        }
        if let at = rest.range(of: " DEFAULT ") { rest = rest[..<at.lowerBound] }
        primaryKey = rest.contains("PRIMARY KEY")
        notNull = rest.contains("NOT NULL")
    }

    /// Turns typed text into a value of this type.
    func value(from text: String) throws -> Value {
        switch type {
        case "INT":
            guard let i = Int64(text.trimmingCharacters(in: .whitespaces)) else {
                throw Failure(message: "\(name) must be a whole number.")
            }
            return .int(i)
        case "FLOAT":
            guard let d = Double(text.trimmingCharacters(in: .whitespaces)), d.isFinite else {
                throw Failure(message: "\(name) must be a number.")
            }
            return .double(d)
        case "BOOL":
            switch text.trimmingCharacters(in: .whitespaces).lowercased() {
            case "true", "t", "yes", "1": return .bool(true)
            case "false", "f", "no", "0": return .bool(false)
            default: throw Failure(message: "\(name) must be true or false.")
            }
        default:
            return .text(text)
        }
    }
}

struct Index: Identifiable, Hashable {
    var name: String
    var unique: Bool
    var fields: String
    var id: String { name }

    /// Reads "UNIQUE by_name (name, tier)".
    init(parsing text: String) {
        unique = text.hasPrefix("UNIQUE ")
        let (name, rest) = AQL.takeName(text.dropFirst(unique ? 7 : 0))
        self.name = name
        fields = rest.trimmingCharacters(in: CharacterSet(charactersIn: " ()"))
    }
}

struct Collection: Identifiable, Hashable {
    var name: String
    var fields: [Field]
    var indexes: [Index]
    /// As the database wrote them, which is also how AQL accepts them.
    private var fieldText: String
    private var indexText: [String]
    var id: String { name }
    /// The fields of the primary key, in its order.
    private(set) var keys: [Field] = []
    /// The primary key, if it has only one field.
    var key: Field? { keys.count == 1 ? keys[0] : nil }

    /// A condition that only one record meets, with its key's values written by add.
    func isRecord(_ key: [Value], _ add: (Value) -> String) -> String {
        zip(keys, key).map { "\(AQL.short($0.name)) = \(add($1))" }.joined(separator: " AND ")
    }

    init(_ r: Row) {
        name = r.text("collection")
        fieldText = r.text("fields")
        indexText = AQL.split(r.text("indexes"), at: ",")
        // After the fields come PRIMARY KEY (a, b), if it has several, and any CHECK (...).
        var several: [String] = [], all: [Field] = []
        for part in AQL.split(fieldText, at: ",") {
            if part.hasPrefix("PRIMARY KEY (") {
                several = AQL.split(String(part.dropFirst(13).dropLast()), at: ",").map { AQL.takeName($0[...]).0 }
            } else if !part.hasPrefix("CHECK (") { all.append(Field(parsing: part)) }
        }
        for i in all.indices where several.contains(all[i].name) { all[i].primaryKey = true }
        fields = all
        keys = several.isEmpty ? all.filter(\.primaryKey) : several.compactMap { n in all.first { $0.name == n } }
        indexes = indexText.map(Index.init(parsing:))
    }

    /// The statements that would make it again.
    var definition: String {
        let n = AQL.short(name)
        var out = "CREATE COLLECTION \(n) WITH SCHEMA {\n  " + AQL.split(fieldText, at: ",").joined(separator: ",\n  ") + "\n};\n"
        for x in indexText {
            let unique = x.hasPrefix("UNIQUE "), rest = unique ? String(x.dropFirst(7)) : x
            let (_, on) = AQL.takeName(rest[...])
            out += "\nCREATE \(unique ? "UNIQUE " : "")INDEX \(rest.dropLast(on.count)) ON \(n)\(on);"
        }
        return out
    }
}

/// A saved SELECT that is read like a table.
struct Shown: Identifiable, Hashable {
    var name: String
    var query: String
    var id: String { name }

    init(_ r: Row) { (name, query) = (r.text("view"), r.text("query")) }

    var definition: String { "CREATE VIEW \(AQL.short(name)) AS\n\(query);\n" }
}

/// What was changed in a table and is not saved yet.
struct Pending: Equatable {
    /// By primary key and then column.
    var edits: [[Value]: [String: Value]] = [:]
    var added: [New] = []
    var removed: Set<[Value]> = []
    struct New: Equatable { var id = UUID(); var values: [String: Value] = [:] }

    /// Changed values, new rows and rows to delete.
    var count: Int { edits.reduce(0) { $0 + (removed.contains($1.key) ? 0 : $1.value.count) } + added.count + removed.count }
    var isEmpty: Bool { edits.isEmpty && added.isEmpty && removed.isEmpty }

    /// The statements that save it, with their values written by add. Rows are deleted
    /// first, so that a new one can take the place of one.
    func statements(_ c: Collection, _ add: (Value) -> String) -> [String] {
        let before = { (a: [Value], b: [Value]) -> Bool in
            for (x, y) in zip(a, b) where x != y { return (x.number ?? 0, x.display) < (y.number ?? 0, y.display) }
            return false
        }
        let n = AQL.short(c.name)
        var out = removed.sorted(by: before).map { "REMOVE FROM \(n) WHERE \(c.isRecord($0, add))" }
        for (key, fields) in edits.sorted(by: { before($0.key, $1.key) }) where !removed.contains(key) {
            let set = fields.sorted { $0.key < $1.key }.map { "\(AQL.short($0)) = \(add($1))" }.joined(separator: ", ")
            out.append("UPDATE \(n) SET \(set) WHERE \(c.isRecord(key, add))")
        }
        for r in added {
            // What was left empty gets its default.
            let given = c.fields.filter { r.values[$0.name, default: .null] != .null }
            out.append("INSERT INTO \(n) { " + given.map { "\(AQL.short($0.name)): \(add(r.values[$0.name]!))" }.joined(separator: ", ") + " }")
        }
        return out
    }
}

struct Claim: Identifiable, Hashable {
    var id: String
    var depth: Int
    var text: String
    var kind: String
    var confidence: Double
    var state: String
    var because: String
    var source: String
    var evidence: String
    var note: String

    init(_ r: Row) {
        let shown = r.text("id")
        id = shown.trimmingCharacters(in: .whitespaces)
        depth = shown.prefix { $0 == " " }.count / 2
        text = r.text("claim")
        kind = r.text("kind")
        confidence = r["confidence"].number ?? 0
        let parts = r.text("state").split(separator: ":", maxSplits: 1)
        state = parts.first.map(String.init) ?? ""
        because = parts.count > 1 ? parts[1].trimmingCharacters(in: .whitespaces) : ""
        let from = r.text("source")
        source = from.hasPrefix("agent:") ? String(from.dropFirst(6)) : from
        evidence = r.text("evidence")
        note = r.text("note")
    }

    var isDecision: Bool { kind == "decision" }

    /// The subject and attribute, and the value as an AQL literal.
    var parts: (subject: String, attribute: String, value: String)? {
        guard !isDecision, kind != "record" else { return nil }
        let (subject, rest) = AQL.takeName(text[...])
        guard rest.first == "." else { return nil }
        let (attribute, tail) = AQL.takeName(rest.dropFirst())
        for op in [" = ", " HAS "] where tail.hasPrefix(op) {
            return (subject, attribute, String(tail.dropFirst(op.count)))
        }
        return nil
    }

    /// The claim that must be checked before this one, if its trouble is only inherited.
    var waitsFor: String? { because.firstMatch(of: #/^(k\d+) is /#).map { String($0.1) } }
    /// The claim or record whose change made this one stale.
    var cause: String? { waitsFor ?? because.firstMatch(of: #/^(k\d+) was /#).map { String($0.1) } }

    /// What to show as the claim: the decision itself, or the assertion.
    var title: String {
        guard isDecision, text.hasPrefix("DECISION ") else { return text }
        return AQL.takeName(text.dropFirst(9)).0
    }
}

struct Branch: Identifiable, Hashable {
    var name, parent, state, creator, created: String
    var id: String { name }
    var isOpen: Bool { state == "open" }
    init(_ r: Row) {
        name = r.text("branch"); parent = r.text("parent"); state = r.text("state")
        creator = r.text("created by"); created = r.text("created")
    }
}

struct Agent: Identifiable, Hashable {
    var name: String
    var sandboxed: Bool
    var trust: Double
    var id: String { name }
    init(_ r: Row) {
        name = r.text("agent"); sandboxed = r["sandboxed"] == .bool(true); trust = r["trust"].number ?? 0
    }
}

struct WorkItem: Identifiable, Hashable {
    var id, title, agent, state, checkpoint, result: String
    var resumed: Int
    init(_ r: Row) {
        id = r.text("task"); title = r.text("title"); agent = r.text("agent"); state = r.text("state")
        checkpoint = r.text("checkpoint"); result = r.text("result"); resumed = r.int("times resumed")
    }
}

/// A relation, as TRACE found it.
struct Edge: Identifiable, Hashable {
    var depth: Int
    var entity, relation, from, to: String
    var weight: Double
    var id: String { entity }
    /// The end nearer to where the search began.
    var parent: String { from == entity ? to : from }
    init(_ r: Row) {
        depth = r.int("depth"); entity = r.text("entity"); relation = r.text("relation")
        from = r.text("from"); to = r.text("to"); weight = r["weight"].number ?? 0
    }
}
