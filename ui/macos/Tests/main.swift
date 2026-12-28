// Tests of Core against a real database. Run them with ./build.sh test
import Foundation

var failures = 0
func check(_ ok: Bool, _ what: String, line: Int = #line) {
    if !ok { failures += 1; print("FAILED line \(line): \(what)") }
}
func same<T: Equatable>(_ got: T, _ want: T, line: Int = #line) {
    check(got == want, "got \(got), want \(want)", line: line)
}

func parsing() {
    let odd = Field(parsing: #""a ""b"", c": INT NOT NULL REFERENCES "my list" ON REMOVE SET NULL"#)
    same(odd.name, #"a "b", c"#); same(odd.type, "INT"); same(odd.references, "my list")
    same(odd.onRemove, "SET NULL"); same(odd.notNull, true); same(odd.primaryKey, false)
    same(Field(parsing: "id: TEXT PRIMARY KEY").primaryKey, true)
    // A name may contain words that are also options.
    same(Field(parsing: #""NOT NULL": BOOL"#).notNull, false)
    same(AQL.split(#"UNIQUE a (x, y), "b, (c" (z)"#, at: ",").map { Index(parsing: $0) }.map(\.name), ["a", "b, (c"])
    same(Index(parsing: "UNIQUE a (x, y)").fields, "x, y")
    same(Value(json: NSNumber(value: true)), .bool(true)); same(Value(json: NSNumber(value: 1)), .int(1))
    same(Value.double(0.63).display, "0.63"); same(Value.double(3).display, "3")
    same(Value.text(#"a"b"#).literal, #""a""b""#)
}

func exporting() {
    let r = ResultSet(json: ["columns": ["a", "b,c"], "rows": [["x\"y", NSNull()], ["two\nlines", 3]]])
    same(r.csv, "a,\"b,c\"\r\n\"x\"\"y\",\r\n\"two\nlines\",3\r\n")
    same(r.jsonText, "[\n  {\"a\": \"x\\\"y\", \"b,c\": null},\n  {\"a\": \"two\\nlines\", \"b,c\": 3}\n]\n")
}

func statements() {
    let t = "-- a; b\nFIND id IN x WHERE n = \"p;\"\"q\";\n\n /* ; */ RECALL *;SELECT 1 -- é;\n"
    func at(_ s: String, _ after: Int = 0) -> String? {
        AQL.statement(in: t, at: (t as NSString).range(of: s).location + after).map { (t as NSString).substring(with: $0) }
    }
    let find = "FIND id IN x WHERE n = \"p;\"\"q\""
    same(at("a; b"), find); same(at("id IN"), find); same(at("q\""), find); same(at(";\n\n"), find)
    same(at("RECALL"), "RECALL *"); same(at("CALL"), "RECALL *"); same(at("LECT"), "SELECT 1"); same(at("é", 2), "SELECT 1")
    same(at("SELECT"), "SELECT 1"); same(at(";SELECT"), "RECALL *")
    check(AQL.statement(in: " ;; -- x", at: 3) == nil, "nothing to run"); check(AQL.statement(in: "", at: 0) == nil, "no text")
    same(AQL.statement(in: "HELP", at: 4), NSRange(location: 0, length: 4)); same(AQL.statement(in: "HELP \"x", at: 7), NSRange(location: 0, length: 7))
}

func pending() {
    let c = Collection(Row(index: ["collection": 0, "fields": 1, "indexes": 2], cells: [.text("my t"), .text("a: INT, b: TEXT, c: BOOL, PRIMARY KEY (a, b)"), .text("")]))
    var p = Pending()
    p.edits[[.int(10), .text("x")]] = ["c": .null]; p.edits[[.int(9), .text("x")]] = ["c": .bool(true)]
    p.edits[[.int(1), .text("gone")]] = ["c": .bool(true)]; p.removed = [[.int(1), .text("gone")]]
    p.added = [Pending.New(values: ["a": .int(3), "b": .text("q\"")])]
    same(p.count, 4)
    same(p.statements(c) { $0.literal }, ["REMOVE FROM \"my t\" WHERE a = 1 AND b = \"gone\"", "UPDATE \"my t\" SET c = TRUE WHERE a = 9 AND b = \"x\"",
                                          "UPDATE \"my t\" SET c = NULL WHERE a = 10 AND b = \"x\"", "INSERT INTO \"my t\" { a: 3, b: \"q\"\"\" }"])
}

func positions() {
    let text = "FIND id IN\n  orders WHERE \"🙂é\" = 1 ~"
    same(AQL.position(of: "line 2, column 25: unexpected", in: text).map { (text as NSString).substring(from: $0) }, "~")
    check(AQL.position(of: "line 9, column 1: x", in: text) == nil, "a line that is not there")
    check(AQL.position(of: "no such field", in: text) == nil, "an error without a position")
}

func importing() {
    let fields = ["id: INT PRIMARY KEY", "name: TEXT NOT NULL", "ok: BOOL", "since: TIMESTAMP"].map(Field.init(parsing:))
    var x = Import("\u{FEFF}Name;id;extra\r\n\"a;\"\"b\"\"\nc\";1;z\r\n\r\n🙂;2\r\n;x\r\n", into: fields)
    check(x.hasHeading, "the heading is recognised"); same(x.columns, ["id": 1, "name": 0]); same(x.rows.count, 3)
    same(x.used.map(\.name), ["id", "name"]); check(x.missing.isEmpty, "nothing needed is missing"); same(x.heading(2), "extra")
    same(try? x.values(Array(x.rows)[0]), [.int(1), .text("a;\"b\"\nc")]); same(try? x.values(Array(x.rows)[1]), [.int(2), .text("🙂")])
    check((try? x.values(Array(x.rows)[2])) == nil, "a word is not a number")
    x.hasHeading = false; x.match()
    same(x.columns, ["id": 0, "name": 1, "ok": 2]); same(x.rows.count, 4); same(x.heading(0), "Column 1")
    // What the grid copies can be pasted, and commas in cells do not mislead.
    let tabs = Import("id\tname\tok\n1\tx, y, z\t\n", into: fields)
    same(try? tabs.values(Array(tabs.rows)[0]), [.int(1), .text("x, y, z"), .null])
    same(Import("name\nx", into: fields).missing.map(\.name), ["id"])
    // Exports come back as they were.
    let r = ResultSet(json: ["columns": ["id", "name"], "rows": [[1, "q\"\r\n,"], [2, ""]]])
    let back = Import(r.csv, into: fields)
    same(back.rows.compactMap { try? back.values($0) }, r.rows)
    same(Import("", into: fields).rows.count, 0)
}

func looking() throws {
    var l = Look(filters: [.equal("select me", .text("a\"b")), .different("x", .null), .equal("y", .null)], condition: "z = 1 -- c")
    same(l.clause, " WHERE \"select me\" = \"a\"\"b\" AND x IS NOT NULL AND y IS NULL AND (z = 1 -- c\n)")
    l = Look(); same(l.clause, "")
    let s = SavedSession(tabs: ["query:1"], page: "query:1", editors: [.init(number: 1, text: "x", name: "n")], looks: ["c": Look(filters: [.equal("a", .double(1e20))])], widths: ["c": ["a": 90]])
    same(try JSONDecoder().decode(SavedSession.self, from: JSONEncoder().encode(s)), s)
    let steps = ResultSet(json: ["columns": ["step", "estimated", "actual", "ms"], "rows": [["1. read every record in c", 5, 900, "1.500"], ["2. sort by n", NSNull(), 3, "0.100"]]]).records.enumerated().map { PlanStep($0, $1) }
    same(steps[0].what, "read every record in c"); check(steps[0].misjudged && !steps[1].misjudged, "a poor estimate is noticed")
    same(PlanStep.slowest(steps), 0); same(steps[1].estimate, nil); same(steps[0].milliseconds, 1.5)
}

func database(_ cli: URL) async throws {
    // Long enough that the socket cannot be reached by its full path.
    let root = FileManager.default.temporaryDirectory.appendingPathComponent("aurex-ui-\(UUID().uuidString)")
    let dir = root.appendingPathComponent(String(repeating: "long name ", count: 12)).appendingPathComponent("db")
    try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    defer { try? FileManager.default.removeItem(at: root) }
    let before = FileManager.default.currentDirectoryPath

    let (c, hello, server) = try await Server.open(dir, cli: cli)
    check(server != nil, "a server was started"); check(Server.isDatabase(dir), "the database exists")
    same(hello.agent, "user"); same(hello.branch, "main")
    let (other, _, second) = try await Server.open(dir, cli: cli)
    check(second == nil, "the running server is reused")
    same(FileManager.default.currentDirectoryPath, before)

    func run(_ aql: String, _ args: [Value] = [], line: Int = #line) async throws -> ResultSet {
        let r = try await c.exec(aql, args)
        check(r.error == nil, "\(aql): \(r.error ?? "")", line: line)
        return r.results.last ?? ResultSet(json: [:])
    }

    // Names and values that need care, through the schema and back.
    _ = try await run(#"CREATE COLLECTION "my list" WITH SCHEMA { id: INT PRIMARY KEY, "a ""b"", c": TEXT NOT NULL, f: FLOAT, ok: BOOL, up: INT REFERENCES "my list" ON REMOVE CASCADE }; CREATE UNIQUE INDEX "by, it" ON "my list" ("a ""b"", c")"#)
    let made = try await run("INSPECT COLLECTIONS")
    let list = Collection(made.records[0])
    same(list.fields.map(\.name), ["id", #"a "b", c"#, "f", "ok", "up"]); same(list.key?.name, "id")
    same(list.fields[4].references, "my list"); same(list.fields[4].onRemove, "CASCADE")
    same(list.indexes.map(\.name), ["by, it"]); same(list.indexes[0].unique, true)

    // A key of several fields, in its own order.
    _ = try await run("CREATE COLLECTION lines WITH SCHEMA { n: INT, \"it em\": TEXT, sale: INT DEFAULT 1 + 2 REFERENCES \"my list\", PRIMARY KEY (sale, \"it em\"), CHECK (n > 0 OR \"it em\" = 'a, b') }")
    let lines = Collection(try await run("INSPECT COLLECTIONS").records.first { $0.text("collection") == "lines" }!)
    same(lines.fields.map(\.name), ["n", "it em", "sale"]); same(lines.keys.map(\.name), ["sale", "it em"]); same(lines.key?.name, nil)
    same(lines.fields[2].references, "my list"); same(lines.fields[2].type, "INT")
    same(lines.isRecord([.int(1), .text("a")]) { $0.literal }, #"sale = 1 AND "it em" = "a""#)
    check(lines.definition.contains(#"PRIMARY KEY (sale, "it em")"#), lines.definition)
    _ = try await run("DROP COLLECTION lines")
    _ = try await run(lines.definition)
    same(Collection(try await run("INSPECT COLLECTIONS").records.first { $0.text("collection") == "lines" }!).definition, lines.definition)
    _ = try await run("DROP COLLECTION lines")

    // Its definition makes the same collection again.
    _ = try await run("CREATE COLLECTION \"order\" WITH SCHEMA { id: INT PRIMARY KEY, who: INT REFERENCES \"my list\" }")
    let all = try await run("INSPECT COLLECTIONS").records.map { Collection($0) }
    _ = try await run("DROP COLLECTION \"order\"; DROP COLLECTION \"my list\"")
    for c in all.sorted(by: { $0.name < $1.name }) { _ = try await run(c.definition) }
    same(try await run("INSPECT COLLECTIONS").records.map { Collection($0) }, all)
    _ = try await run("DROP COLLECTION \"order\"")

    let hard = "it's \"x\"; DROP COLLECTION y; -- \n $1 🙂"
    let big = Int64.max - 1
    let values: [Value] = [.int(big), .text(hard), .double(3), .bool(true), .null]
    _ = try await run("INSERT INTO \(AQL.name("my list")) { \(list.fields.enumerated().map { "\(AQL.name($1.name)): $\($0 + 1)" }.joined(separator: ", ")) }", values)
    let found = try await run("FIND RECORDS IN \"my list\"")
    same(found.rows[0][0], .int(big)); same(found.rows[0][1], .text(hard))
    same(found.rows[0][2].number, 3); same(found.rows[0][3], .bool(true)); same(found.rows[0][4], .null)

    // A typed condition cannot reach the rest of the statement.
    let typed = try await run("FIND RECORDS IN \"my list\" WHERE \(AQL.condition("ok = TRUE -- all")) LIMIT 1")
    same(typed.rows.count, 1)
    let escape = try await c.exec("FIND RECORDS IN \"my list\" WHERE \(AQL.condition("ok = TRUE; DROP COLLECTION \"my list\""))")
    check(escape.error != nil, "a condition holding another statement is refused")

    // Claims, and claims that rest on others.
    _ = try await run(#"REMEMBER "Acme = Corp".rev = 1 AS FACT EVIDENCE "e" NOTE "n"; REMEMBER a.b HAS "x = y" DERIVED FROM k1; DECIDE "Say ""hi""" BECAUSE k2"#)
    let claims = Dictionary(uniqueKeysWithValues: try await run("RECALL *").records.map(Claim.init).map { ($0.id, $0) })
    same(claims["k1"]?.parts?.subject, "Acme = Corp"); same(claims["k1"]?.parts?.value, "1"); same(claims["k1"]?.note, "n")
    same(claims["k2"]?.parts?.attribute, "b"); same(claims["k2"]?.parts?.value, #""x = y""#)
    same(claims["k3"]?.title, #"Say "hi""#); check(claims["k3"]?.parts == nil, "a decision has no attribute")
    let tree = try await run("IMPACT k1").records.map(Claim.init)
    same(tree.map(\.id), ["k1", "k2", "k3"]); same(tree.map(\.depth), [0, 1, 2])
    _ = try await run("REVISE k1 TO 2")
    let stale = try await run("RECALL * WHERE state = \"stale\" INCLUDE STALE").records.map(Claim.init)
    same(Set(stale.map(\.id)), ["k2", "k3"]); same(stale.first { $0.id == "k2" }?.state, "stale")
    same(stale.first { $0.id == "k2" }?.cause, "k1"); check(stale.first { $0.id == "k2" }?.waitsFor == nil, "k2 can be checked at once")
    same(stale.first { $0.id == "k3" }?.waitsFor, "k2")
    let wrong = "RECALL a;\n  RECALL b ~", said = try await c.exec(wrong).error ?? ""
    same(AQL.position(of: said, in: wrong).map { (wrong as NSString).substring(from: $0) }, "~")
    check(stale.allSatisfy { !$0.because.isEmpty }, "stale claims say why")

    _ = try await run("CONNECT a TO b AS r; CONNECT b TO c AS s")
    let edges = try await run("TRACE FROM c INCOMING").records.map(Edge.init)
    same(edges.map(\.entity), ["b", "a"]); same(edges.map(\.parent), ["c", "b"]); same(edges.map(\.from), ["b", "a"])

    // Results of statements before a failure are kept, and sessions are separate.
    let partial = try await c.exec("RECALL *; FIND x IN nowhere")
    same(partial.results.count, 1); check(partial.error?.contains("nowhere") == true, "the error is given")
    let begun = try await other.exec("BRANCH side; BEGIN")
    same(begun.inTransaction, true); same(begun.branch, "side")
    same(try await c.exec("RECALL *").branch, "main")
    same(begun.blocking, true)
    same(try await other.exec("ROLLBACK").blocking, false)
    let beside = try await other.exec("BEGIN CONCURRENT")
    same(beside.inTransaction, true); same(beside.blocking, false)
    _ = try await other.exec("ROLLBACK")

    // Filters are accepted as conditions.
    for l in [Look(filters: [.equal("f", .double(3)), .equal("ok", .bool(true)), .equal(#"a "b", c"#, .text(hard)), .equal("up", .null)]), Look(filters: [.different("f", .double(1e20)), .different("ok", .null)], condition: "id > 1 OR ok")] {
        let q = "FIND RECORDS IN \"my list\"" + l.clause.replacingOccurrences(of: "OR ok", with: "OR ok = TRUE")
        same(try await run(q).rows.count, 1)
    }

    // Stopping what runs leaves the session usable.
    async let long = c.exec(String(repeating: "RECALL *;", count: 100_000))
    try await Task.sleep(nanoseconds: 600_000_000)
    let asked = Date()
    c.stop()
    let halted = try await long
    check(halted.error?.contains("stopped") == true, "a running query is stopped: \(halted.error ?? "it finished")")
    check(Date().timeIntervalSince(asked) < 3, "and soon")
    same(try await c.exec("RECALL *").error, nil)

    // A reply far larger than one read.
    let many = (0..<5000).map { "{ id: \($0), name: \"\(String(repeating: "x", count: 200))\" }" }.joined(separator: ", ")
    _ = try await run("CREATE COLLECTION big WITH SCHEMA { id: INT PRIMARY KEY, name: TEXT }; INSERT INTO big \(many)")
    let start = Date()
    same(try await run("FIND RECORDS IN big").rows.count, 5000)
    print(String(format: "5,000 records of 200 bytes: %.0f ms", Date().timeIntervalSince(start) * 1000))

    // Stopping the server ends every session cleanly and frees the database.
    server?.stop()
    do {
        _ = try await c.exec("RECALL *")
        check(false, "a lost connection is an error")
    } catch let e as Failure { check(e.lostConnection, "the failure says the connection was lost") }
    let (again, _, third) = try await Server.open(dir, cli: cli)
    same(try await again.exec("FIND COUNT(*) IN big").results[0].rows[0][0], .int(5000))
    third?.stop()

    // A database held by a program that does not share it.
    let holder = Process(), pipe = Pipe()
    holder.executableURL = cli
    holder.arguments = ["-db", "."]
    holder.currentDirectoryURL = dir
    holder.standardInput = pipe
    try holder.run()
    try await Task.sleep(nanoseconds: 700_000_000)
    do {
        _ = try await Server.open(dir, cli: cli)
        check(false, "a database in use is refused")
    } catch let e as Failure { check(e.message.hasPrefix("Another program"), e.message) }
    try pipe.fileHandleForWriting.close()
    holder.waitUntilExit()
}

parsing()
statements()
pending()
positions()
exporting()
importing()
try looking()
do { try await database(URL(fileURLWithPath: CommandLine.arguments[1])) } catch {
    failures += 1
    print("FAILED: \(error.localizedDescription)")
}
print(failures == 0 ? "ok" : "\(failures) failed")
exit(failures == 0 ? 0 : 1)
