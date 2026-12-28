import Foundation

/// A value in a result, or a parameter.
enum Value: Hashable {
    case null, bool(Bool), int(Int64), double(Double), text(String)

    init(json: Any?) {
        switch json {
        case let s as String:
            self = .text(s)
        case let n as NSNumber:
            if CFGetTypeID(n) == CFBooleanGetTypeID() {
                self = .bool(n.boolValue)
            } else if CFNumberIsFloatType(n) {
                self = .double(n.doubleValue)
            } else {
                self = .int(n.int64Value)
            }
        case nil, is NSNull:
            self = .null
        default:
            self = .text(String(describing: json!))
        }
    }

    var json: Any {
        switch self {
        case .null: return NSNull()
        case .bool(let b): return b
        case .int(let i): return NSNumber(value: i)
        case .double(let d): return NSNumber(value: d)
        case .text(let s): return s
        }
    }

    /// As shown to people. A missing value is empty.
    var display: String {
        switch self {
        case .null: return ""
        case .bool(let b): return b ? "true" : "false"
        case .int(let i): return String(i)
        case .double(let d): return d == d.rounded() && abs(d) < 1e15 ? String(format: "%.0f", d) : String(d)
        case .text(let s): return s
        }
    }

    /// As written in AQL.
    var literal: String {
        switch self {
        case .null: return "NULL"
        case .text(let s): return AQL.quote(s)
        case .bool(let b): return b ? "TRUE" : "FALSE"
        default: return display
        }
    }

    var isNumber: Bool {
        switch self {
        case .int, .double: return true
        default: return false
        }
    }

    var number: Double? {
        switch self {
        case .int(let i): return Double(i)
        case .double(let d): return d
        default: return nil
        }
    }
}

enum AQL {
    static func quote(_ s: String) -> String { "\"" + s.replacingOccurrences(of: "\"", with: "\"\"") + "\"" }

    /// A name, always quoted: quoting is allowed everywhere and never changes the meaning.
    static func name(_ s: String) -> String { quote(s) }

    /// A name for people to read, quoted if it is not plainly a name.
    static func short(_ s: String) -> String {
        let plain = s.first.map { $0.isASCII && $0.isLetter } == true && s.allSatisfy { $0.isASCII && ($0.isLetter || $0.isNumber || $0 == "_") }
        return plain && !words.contains(s.uppercased()) ? s : quote(s)
    }

    static let words = """
        REMEMBER REVISE VALIDATE EMBED CONFIRM INVALIDATE DECIDE RECONCILE PREFER RECALL WHY IMPACT HISTORY AS HAS \
        FACT OBSERVATION HYPOTHESIS INFERENCE CONFIDENCE SOURCE EVIDENCE DERIVED FROM VALID UNTIL NOTE EMBEDDING \
        MATCHING NEAR WHERE REQUIRE INCLUDE STALE ALL AT OF BUDGET TOKENS LIMIT OFFSET BECAUSE WRONG BRANCH TARGET USE \
        INSPECT MERGE DISCARD AGENT AGENTS REGISTER SANDBOXED ASSIGN TASK TASKS RESUME CHECKPOINT STATE COMPLETE RESULT \
        CREATE DROP COLLECTION COLLECTIONS WITH SCHEMA PRIMARY KEY NOT NULL REFERENCES ON REMOVE REFUSE CASCADE SET \
        INSERT INTO FIND RECORDS IN GROUP BY HAVING ORDER ASC DESC UPDATE UNIQUE INDEX EXPLAIN ANALYZE CONNECT TO \
        DISCONNECT TRACE VIA OUTGOING INCOMING BOTH DEPTH MIN WEIGHT PATH CONTAINS STARTS ENDS BETWEEN IS AND OR TRUE \
        FALSE BEGIN COMMIT ROLLBACK HELP INT TEXT FLOAT BOOL TIMESTAMP UUID COUNT SUM AVG MAX DISTINCT BRANCHES \
        CONFLICTS DECISIONS SOURCES GRAPH ENTITIES ROUTER DATABASE DECIMAL ALTER ADD FIELD RENAME FILL TOKEN TOKENS \
        FOR REVOKE STATEMENTS PER MINUTE SECONDS NONE BACKUP PRUNE HISTORY BEFORE START FINISH FAIL ACTION ACTIONS AGAIN \
        JOIN LEFT INNER LIKE SELECT TABLE VALUES DELETE COLUMN IF EXISTS CONCURRENT ADVICE
        """.split(separator: " ").map(String.init)

    /// A condition typed by the user, closed off so that it cannot continue into the
    /// rest of the statement. The new line ends any comment in it.
    static func condition(_ s: String) -> String { "(" + s + "\n)" }

    /// Where "line 2, column 8: …" points in the text, in UTF-16 units.
    static func position(of error: String, in text: String) -> Int? {
        guard let m = error.firstMatch(of: #/^line (\d+), column (\d+):/#), let line = Int(m.1), let column = Int(m.2) else { return nil }
        let lines = text.split(separator: "\n", omittingEmptySubsequences: false)
        guard line >= 1, line <= lines.count, column >= 1 else { return nil }
        let before = lines[..<(line - 1)].reduce(0) { $0 + $1.utf16.count + 1 }
        // Columns count characters as Unicode does, not as they look.
        return before + lines[line - 1].unicodeScalars.prefix(column - 1).reduce(0) { $0 + ($1.value > 0xFFFF ? 2 : 1) }
    }

    /// Splits at a separator that is outside quotes and brackets.
    static func split(_ s: String, at separator: Character) -> [String] {
        var parts = [""], quote: Character?, depth = 0
        for c in s {
            if let q = quote {
                if c == q { quote = nil }
            } else if c == "\"" || c == "'" {
                quote = c
            } else if c == "(" {
                depth += 1
            } else if c == ")" {
                depth -= 1
            } else if c == separator && depth == 0 {
                parts.append("")
                continue
            }
            parts[parts.count - 1].append(c)
        }
        return parts.map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }
    }

    /// Takes a name, quoted or not, from the front of the text.
    static func takeName(_ s: Substring) -> (String, Substring) {
        guard s.first == "\"" else {
            let end = s.firstIndex { !($0.isLetter || $0.isNumber || $0 == "_" || $0 == "-") } ?? s.endIndex
            return (String(s[..<end]), s[end...])
        }
        var name = "", i = s.index(after: s.startIndex)
        while i < s.endIndex {
            let next = s.index(after: i)
            if s[i] == "\"" {
                guard next < s.endIndex, s[next] == "\"" else { return (name, s[next...]) }
                name.append("\"")
                i = s.index(after: next)
            } else {
                name.append(s[i])
                i = next
            }
        }
        return (name, "")
    }
}

/// The outcome of one statement.
struct ResultSet: Identifiable {
    let id = UUID()
    var message = ""
    var columns: [String] = []
    var rows: [[Value]] = []
    var notices: [String] = []

    init(json: [String: Any]) {
        message = json["message"] as? String ?? ""
        columns = json["columns"] as? [String] ?? []
        rows = (json["rows"] as? [[Any]] ?? []).map { $0.map { Value(json: $0) } }
        notices = json["notices"] as? [String] ?? []
    }

    /// For spreadsheets. A missing value is left empty.
    var csv: String {
        let cell = { (s: String) in s.contains { ",\"\n\r".contains($0) } ? AQL.quote(s) : s }
        return ([columns.map(cell)] + rows.map { $0.map { cell($0.display) } }).map { $0.joined(separator: ",") + "\r\n" }.joined()
    }

    /// Rows whose cells are found by column name.
    var records: [Row] {
        let index = Dictionary(columns.enumerated().map { ($1, $0) }, uniquingKeysWith: { a, _ in a })
        return rows.map { Row(index: index, cells: $0) }
    }
}

struct Row {
    let index: [String: Int]
    let cells: [Value]
    subscript(_ column: String) -> Value { index[column].flatMap { $0 < cells.count ? cells[$0] : nil } ?? .null }
    func text(_ column: String) -> String { self[column].display }
    func int(_ column: String) -> Int { Int(self[column].number ?? 0) }
}

struct Failure: LocalizedError {
    var message: String
    var lostConnection = false
    var errorDescription: String? { message }
}
