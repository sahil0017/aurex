import Foundation

/// A condition on one field, made by pointing at a value.
struct Filter: Hashable, Codable {
    var field: String
    var op: String
    /// As AQL. Empty for IS NULL and IS NOT NULL.
    var literal = ""

    static func equal(_ field: String, _ v: Value) -> Filter {
        v == .null ? Filter(field: field, op: "IS NULL") : Filter(field: field, op: "=", literal: v.literal)
    }
    static func different(_ field: String, _ v: Value) -> Filter {
        v == .null ? Filter(field: field, op: "IS NOT NULL") : Filter(field: field, op: "!=", literal: v.literal)
    }

    /// What can be asked of a column, with the words for it.
    static func choices(_ type: String) -> [(op: String, name: String)] {
        let null = [("IS NULL", "is null"), ("IS NOT NULL", "is not null")]
        let same = [("=", "equals"), ("!=", "does not equal")]
        let order = [("<", "is less than"), ("<=", "is at most"), (">", "is more than"), (">=", "is at least")]
        switch type {
        case "TEXT": return [("CONTAINS", "contains"), ("STARTS WITH", "starts with"), ("ENDS WITH", "ends with")] + same + null
        case "BOOL", "UUID": return same + null
        default: return same + order + null
        }
    }

    /// For people. AQL accepts it too.
    var text: String { [AQL.short(field), op, literal].filter { !$0.isEmpty }.joined(separator: " ") }
}

/// Which records of a collection are shown, and in what order.
struct Look: Hashable, Codable {
    var filters: [Filter] = []
    /// Typed by the user.
    var condition = ""
    var orderBy: String?
    var ascending = true

    /// With the word WHERE, or empty.
    var clause: String {
        let all = filters.map(\.text) + (condition.isEmpty ? [] : [AQL.condition(condition)])
        return all.isEmpty ? "" : " WHERE " + all.joined(separator: " AND ")
    }
}

struct SavedQuery: Hashable, Codable, Identifiable {
    var name: String
    var text: String
    var id: String { name }
}

/// What was open in a database, to be opened again next time.
struct SavedSession: Equatable, Codable {
    struct Editor: Equatable, Codable {
        var number: Int
        var text: String
        var name: String?
        var file: String?
    }
    var tabs: [String] = []
    var page = ""
    var preview: String?
    var editors: [Editor] = []
    var looks: [String: Look] = [:]
    /// Of columns that were resized, by collection and field.
    var widths: [String: [String: Double]] = [:]
}

/// One step of a plan, from a row of EXPLAIN.
struct PlanStep: Identifiable, Hashable {
    var id: Int
    var what: String
    var estimate, actual: Int?
    var milliseconds: Double?

    init(_ i: Int, _ r: Row) {
        id = i
        let s = r.text("step")
        what = s.firstMatch(of: #/^\d+\. /#).map { String(s[$0.range.upperBound...]) } ?? s
        estimate = r["estimated"].number.map { Int($0) }
        actual = r["actual"].number.map { Int($0) }
        milliseconds = Double(r.text("ms"))
    }

    var readsEverything: Bool { what.hasPrefix("read every record") }

    /// Whether the estimate was far enough out to have misled the planner.
    var misjudged: Bool {
        guard let estimate, let actual else { return false }
        let (low, high) = (min(estimate, actual), max(estimate, actual))
        return high >= 100 && high >= 10 * max(low, 1)
    }

    /// The step that took most of the time, if one did.
    static func slowest(_ all: [PlanStep]) -> Int? {
        let total = all.reduce(0) { $0 + ($1.milliseconds ?? 0) }
        guard all.count > 1, total > 0, let most = all.max(by: { ($0.milliseconds ?? 0) < ($1.milliseconds ?? 0) }) else { return nil }
        return most.milliseconds! >= total * 0.5 ? most.id : nil
    }
}
