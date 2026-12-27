import Foundation

/// Rows from a CSV file or a spreadsheet, on their way into a collection.
struct Import {
    /// Every line, the heading included.
    var lines: [[String]]
    var hasHeading: Bool
    /// The column each field is taken from. A field that is not here gets no value.
    var columns: [String: Int] = [:]
    let fields: [Field]

    init(_ text: String, into fields: [Field]) {
        self.fields = fields
        lines = Self.parse(text)
        let first = (lines.first ?? []).map { $0.trimmingCharacters(in: .whitespaces).lowercased() }
        hasHeading = fields.contains { first.contains($0.name.lowercased()) }
        match()
    }

    /// Pairs fields with columns, by name if there is a heading and by position if not.
    mutating func match() {
        let first = (lines.first ?? []).map { $0.trimmingCharacters(in: .whitespaces).lowercased() }
        columns = [:]
        for (i, f) in fields.enumerated() {
            columns[f.name] = hasHeading ? first.firstIndex(of: f.name.lowercased()) : i < first.count ? i : nil
        }
    }

    var rows: ArraySlice<[String]> { lines.dropFirst(hasHeading ? 1 : 0) }
    var width: Int { lines.prefix(1000).map(\.count).max() ?? 0 }
    var used: [Field] { fields.filter { columns[$0.name] != nil } }
    /// Fields that need a value but have no column.
    var missing: [Field] { fields.filter { ($0.primaryKey || $0.notNull) && columns[$0.name] == nil } }

    func heading(_ column: Int) -> String {
        let name = hasHeading && column < lines[0].count ? lines[0][column].trimmingCharacters(in: .whitespaces) : ""
        return name.isEmpty ? "Column \(column + 1)" : name
    }

    /// The values of a row for the fields in use. An empty cell is a missing value, unless
    /// the field is text that must have one.
    func values(_ row: [String]) throws -> [Value] {
        try used.map { f in
            let at = columns[f.name]!, text = at < row.count ? row[at] : ""
            if text.isEmpty {
                if !f.primaryKey && !f.notNull { return .null }
                if f.type != "TEXT" || f.primaryKey { throw Failure(message: "\(f.name) must have a value.") }
            }
            return try f.value(from: text)
        }
    }

    /// Splits text into rows of cells. The separator is whichever of tab, comma and
    /// semicolon the first line has most of. Quoted cells may hold separators, line
    /// breaks and doubled quotes.
    static func parse(_ text: String) -> [[String]] {
        var bytes = Array(text.utf8)
        if bytes.starts(with: [0xEF, 0xBB, 0xBF]) { bytes.removeFirst(3) }
        let quote = UInt8(ascii: "\""), cr = UInt8(13), lf = UInt8(10)
        var counts: [UInt8: Int] = [:], quoted = false
        for b in bytes {
            if b == quote { quoted.toggle() } else if quoted { continue } else if b == cr || b == lf { if !counts.isEmpty { break } }
            else if b == 9 || b == UInt8(ascii: ",") || b == UInt8(ascii: ";") { counts[b, default: 0] += 1 }
        }
        let separator = counts.max { ($0.value, $1.key) < ($1.value, $0.key) }?.key ?? UInt8(ascii: ",")

        var out: [[String]] = [], row: [String] = [], cell: [UInt8] = [], i = 0
        quoted = false
        func endCell() { row.append(String(decoding: cell, as: UTF8.self)); cell.removeAll(keepingCapacity: true) }
        func endRow() {
            endCell()
            if row.contains(where: { !$0.isEmpty }) { out.append(row) }
            row = []
        }
        while i < bytes.count {
            let b = bytes[i]
            if quoted {
                if b != quote { cell.append(b) } else if i + 1 < bytes.count, bytes[i + 1] == quote { cell.append(quote); i += 1 } else { quoted = false }
            } else if b == quote && cell.isEmpty { quoted = true }
            else if b == separator { endCell() }
            else if b == lf || b == cr {
                if b == cr, i + 1 < bytes.count, bytes[i + 1] == lf { i += 1 }
                endRow()
            } else { cell.append(b) }
            i += 1
        }
        endRow()
        return out
    }
}
