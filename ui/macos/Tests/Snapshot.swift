// Part of ./build.sh snapshot DATABASE FOLDER only: goes through the app and saves a
// picture of every page and form, which needs no permission to record the screen.
import SwiftUI

@MainActor enum Snapshot {
    static var awake: NSObjectProtocol?
    static var guest: Any?

    static func start(_ store: Store) {
        let env = ProcessInfo.processInfo.environment
        guard let db = env["AUREX_DB"], let out = env["AUREX_OUT"] else { return }
        // Nothing left from the last run may open again.
        if let id = Bundle.main.bundleIdentifier { UserDefaults.standard.removePersistentDomain(forName: id) }
        // AppKit would bring windows back into sight.
        let free: @convention(block) (NSWindow, NSRect, NSScreen?) -> NSRect = { _, r, _ in r }
        method_setImplementation(class_getInstanceMethod(NSWindow.self, #selector(NSWindow.constrainFrameRect(_:to:)))!, imp_implementationWithBlock(free))
        // In the background, macOS would stretch every pause.
        awake = ProcessInfo.processInfo.beginActivity(options: [.userInitiated, .latencyCritical], reason: "checks")
        // The checks send their events to the window itself. Real ones, from whoever is using
        // the Mac, would disturb them. Only ⌘Q gets through.
        guest = NSEvent.addLocalMonitorForEvents(matching: [.keyDown, .leftMouseDown, .leftMouseUp, .rightMouseDown, .leftMouseDragged, .scrollWheel]) { e in
            if e.type == .keyDown, e.modifierFlags.contains(.command), e.charactersIgnoringModifiers == "q" { return e }
            if e.type != .scrollWheel && e.type != .leftMouseDragged { print("ignored", e.type == .keyDown ? "a key" : "a click") }
            return nil
        }
        Task {
            do { try await run(store, URL(fileURLWithPath: db), URL(fileURLWithPath: out)) } catch { print("FAILED:", error.localizedDescription) }
            NSApp.terminate(nil)
        }
    }

    /// Out of sight, and deaf to clicks wherever it ends up.
    static func away(_ w: NSWindow) {
        w.ignoresMouseEvents = true
        w.setFrameOrigin(NSPoint(x: -6000, y: 200))
        if w.frame.minX > -5000 { print("the window stays in sight at \(w.frame.origin)") }
    }

    static func pause(_ ms: UInt64 = 400) async { try? await Task.sleep(nanoseconds: ms * 1_000_000) }

    static func run(_ store: Store, _ db: URL, _ out: URL) async throws {
        setvbuf(stdout, nil, _IOLBF, 0)
        try FileManager.default.createDirectory(at: out, withIntermediateDirectories: true)
        let window = NSApp.windows.first { $0.contentView != nil && $0.frame.width > 400 }!
        window.setContentSize(NSSize(width: 1180, height: 760))
        // Out of the way of whoever is using the Mac.
        NSApp.setActivationPolicy(.accessory)
        away(window)
        func shoot(_ name: String, _ w: NSWindow) throws {
            let v = w.contentView!.superview ?? w.contentView!
            v.layoutSubtreeIfNeeded()
            // As it is on the screen, with what lies under the translucent parts. An app may
            // look at its own windows, but Swift no longer offers the function.
            typealias Look = @convention(c) (CGRect, UInt32, UInt32, UInt32) -> Unmanaged<CGImage>?
            if let f = dlsym(UnsafeMutableRawPointer(bitPattern: -2), "CGWindowListCreateImage"),
               let image = unsafeBitCast(f, to: Look.self)(.null, 1 << 3, UInt32(w.windowNumber), 1)?.takeRetainedValue(), image.width >= Int(v.bounds.width) {
                try NSBitmapImageRep(cgImage: image).representation(using: .png, properties: [:])!.write(to: out.appendingPathComponent(name + ".png"))
                return
            }
            let rep = v.bitmapImageRepForCachingDisplay(in: v.bounds)!
            v.cacheDisplay(in: v.bounds, to: rep)
            try rep.representation(using: .png, properties: [:])!.write(to: out.appendingPathComponent(name + ".png"))
        }
        func form<V: View>(_ name: String, _ v: V) async throws {
            let w = NSWindow(contentViewController: NSHostingController(rootView: v.environmentObject(store)))
            w.orderFront(nil)
            away(w)
            await pause()
            try shoot(name, w)
            w.close()
        }
        await pause()
        try shoot("00-welcome", window)
        await store.open(db)
        guard store.phase == .open else { throw Failure(message: store.problem ?? "not open") }
        let sales = store.newQuery("-- Sales by region\nFIND customer.region.name AS region, COUNT(*) AS orders, SUM(total) AS sales\n  IN orders GROUP BY customer.region.name ORDER BY sales DESC;\nRECALL acme WHERE confidence > 0.5 LIMIT 3;\n")
        // The other half of the checks, which runs beside the first on a copy of the database.
        if ProcessInfo.processInfo.environment["AUREX_PART"] == "2" {
            await sales.run(sales.text)
            try await rows(store, window, shoot)
            try await branching(store, window, shoot)
            try await actions(store, sales, window, shoot)
            print("done")
            return
        }
        let pages: [(String, Page)] = [("01-overview", .overview), ("02-claims", .claims), ("03-decisions", .decisions), ("04-review", .review),
                                       ("05-relations", .relations), ("06-tasks", .tasks), ("07-branches", .branches),
                                       ("08-records", .collection("customers")), ("10-health", .health), ("11-aql", .query(1))]
        for (name, page) in pages {
            store.page = page
            if page == .query(1) { await sales.run(sales.text) }
            await pause(700)
            try shoot(name, window)
        }
        let customers = store.collections.first { $0.name == "customers" }!
        let row = try await store.read("FIND RECORDS IN customers WHERE id = 4").records[0]
        let claims = try await store.read("RECALL * INCLUDE ALL").records.map(Claim.init)
        try await form("20-claim", NewClaim())
        try await form("21-decision", NewDecision())
        try await form("22-detail", ClaimDetail(id: "k2").frame(width: 400, height: 640))
        try await form("23-revise", Revise(claim: claims.first { $0.id == "k1" }!))
        try await form("24-record", RecordForm(collection: customers, row: row))
        try await form("25-collection", NewCollection())
        try await form("26-merge", MergeBranch(branch: store.branches.first { $0.name == "pessimistic" }!))
        try await form("27-structure", Structure(collection: customers).frame(width: 700, height: 460))
        try await form("28-connect", Connect(from: "acme"))
        await sales.run("FIND id IN customers WHERE name = \"Acme\"", explain: "EXPLAIN ANALYZE ")
        store.page = .query(1)
        await pause()
        try shoot("12-explain", window)
        sales.panel = .messages
        await pause(300)
        try shoot("13-messages", window)
        try await form("29-sidebar", Sidebar().listStyle(.inset).frame(width: 220, height: 560))
        try await form("34-map", ReasonMap(id: "k2").frame(width: 980, height: 520))
        NSApp.appearance = NSAppearance(named: NSApp.effectiveAppearance.bestMatch(from: [.aqua, .darkAqua]) == .aqua ? .darkAqua : .aqua)
        for (name, page) in [("30-claims-other", Page.claims), ("31-relations-other", .relations), ("32-aql-other", .query(1))] {
            store.page = page
            await pause()
            try shoot(name, window)
        }
        try await interface(store, sales, window, shoot)
        try await more(store, window, shoot)
        try await form("41-import", ImportSheet(collection: store.collections.first { $0.name == "customers" }!,
                                                text: "Name;id;tier;since\nVandelay;20;2;2025-01-01\n\"Stark; Sons\";21;many;\nWayne;22;1;\n", from: "customers.csv"))
        try await form("42-changes", Changes(statements: ["UPDATE customers SET name = \"Globex Ltd\", tier = 2 WHERE id = 2", "UPDATE customers SET since = NULL WHERE id = 5"], discard: {}, save: {}))
        try await again(store, db)
        store.page = .overview
        await pause()
        try shoot("40-toast", window)
        print("done")
    }

    /// For what is true at once, must not happen, or changes something: looks only once.
    static func check(_ ok: Bool, _ what: String) { print(ok ? "ok    " : "FAILED", what) }

    /// For what takes the app a moment: looks again until it is true, for ten seconds at most.
    static func expect(_ ok: @autoclosure () async throws -> Bool, _ what: @autoclosure () -> String) async rethrows {
        check(try await until(try await ok()), what())
    }

    @discardableResult
    static func until(_ ok: @autoclosure () async throws -> Bool) async rethrows -> Bool {
        let end = Date(timeIntervalSinceNow: 10)
        while Date() < end { if try await ok() { return true }; await pause(50) }
        return try await ok()
    }

    /// Whether typing goes into some text.
    static func typing(_ window: NSWindow) -> Bool { window.firstResponder is NSTextView }

    /// Presses a shortcut, once something is there to take it.
    static func shortcut(_ window: NSWindow, _ s: String, _ code: UInt16, _ flags: NSEvent.ModifierFlags) async {
        await until(window.performKeyEquivalent(with: NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: flags, timestamp: 0, windowNumber: window.windowNumber,
                                                                       context: nil, characters: s, charactersIgnoringModifiers: s, isARepeat: false, keyCode: code)!))
    }

    /// Types into the app as a person would.
    static func interface(_ store: Store, _ sales: QueryTab, _ window: NSWindow, _ shoot: (String, NSWindow) throws -> Void) async throws {
        func key(_ s: String, _ code: UInt16 = 0) {
            for down in [NSEvent.EventType.keyDown, .keyUp] {
                window.sendEvent(NSEvent.keyEvent(with: down, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: window.windowNumber,
                                                  context: nil, characters: s, charactersIgnoringModifiers: s, isARepeat: false, keyCode: code)!)
            }
        }
        window.makeKeyAndOrderFront(nil)
        away(window)
        store.page = .overview
        store.searching = true
        await pause()
        await until(typing(window))
        for c in "churn" { key(String(c)) }
        await pause(1000)
        try shoot("35-palette", window)
        key("\r", 36)
        await pause()
        await expect(!store.searching && store.page == .claims && store.claim == "k2", "the palette finds a claim and opens it (\(store.claim ?? "none"))")
        try shoot("36-found", window)
        store.show(claim: try await store.read("RECALL * WHERE id = \"k1\"").records.map(Claim.init)[0])
        check(store.claim == "k1" && store.trail == ["k2"], "a claim opened from another remembers the way back")
        store.back()
        check(store.claim == "k2" && store.trail.isEmpty, "and goes back")
        store.searching = true
        await pause()
        await until(typing(window))
        key("\u{F701}", 125); key("\r", 36)
        await pause()
        await expect(store.page == .review, "the arrow keys choose")
        store.searching = true
        await pause()
        await until(typing(window))
        key("\u{1B}", 53)
        await pause(300)
        await expect(!store.searching, "Escape closes the palette")

        store.asOf = Date(timeIntervalSinceNow: -86400 * 365)
        store.page = .claims
        await pause()
        try shoot("37-past", window)
        store.page = .review
        check(store.asOf == nil, "leaving the claims returns to the present")

        // The tree, tabs and grid.
        func find<V: NSView>(_ type: V.Type, in v: NSView?) -> [V] {
            guard let v, !v.isHiddenOrHasHiddenAncestor else { return [] }
            return ((v as? V).map { [$0] } ?? []) + v.subviews.flatMap { find(type, in: $0) }
        }
        store.page = .overview
        await pause(300)
        let tree = find(NSOutlineView.self, in: window.contentView?.superview).first
        await until((tree?.numberOfRows ?? 0) > 8)
        var reached = Set<Page>()
        for i in 0..<(tree?.numberOfRows ?? 0) {
            tree?.selectRowIndexes([i], byExtendingSelection: false)
            await pause(80)
            if let p = store.page { reached.insert(p) }
        }
        check(reached.isSuperset(of: [.review, .claims, .collection("customers"), .collection("orders"), .health]), "the tree opens what is chosen (\(reached.map(store.title).sorted()) of \(tree?.numberOfRows ?? 0) rows)")
        store.page = .claims
        store.page = .collection("orders")
        check(store.tabs.contains(.collection("orders")) && !store.tabs.contains(.claims), "looking around reuses one tab")
        store.keep(tab: .collection("orders"))
        store.page = .collection("customers")
        check(store.tabs.contains(.collection("orders")), "a kept tab stays")
        await pause()
        func customers() -> CopyingTable? {
            find(CopyingTable.self, in: window.contentView).first { ($0.delegate as? Grid.Coordinator)?.grid?.columns.contains("tier") == true }
        }
        await until((customers()?.delegate as? Grid.Coordinator)?.grid?.rows.count == 5)
        let grid = customers()
        let editor = grid?.delegate as? Grid.Coordinator
        check(editor?.edit(1, 1) == true && editor?.edit(1, 0) == false, "a cell can be edited, but not a primary key")
        editor?.edit(1, 1)
        for c in "Globex Ltd" { key(String(c)) }
        // Straight on to another cell, without finishing this one.
        editor?.edit(3, 1)
        await pause(300)
        key("U"); key("\t", 48)
        await pause(300)
        key("7")
        // Another program adds a record above the one being edited.
        _ = try await store.read("INSERT INTO customers { id: 0, name: \"Zeroth\" }")
        await store.refresh()
        await until(editor?.grid?.rows.count == 6)
        await pause(300)
        key("\r", 36)
        func drafted() -> [String] { editor?.grid.map { g in g.rows.map { "\($0[0].display) \($0[1].display) \($0[2].display)" } } ?? [] }
        await expect(drafted().contains("2 Globex Ltd 2") && drafted().contains("4 U 7") && drafted().contains("3 Initech 3"), "each edit stays with its record: \(drafted())")
        _ = try await store.read("REMOVE FROM customers WHERE id = 0")
        await store.refresh()
        await until(editor?.grid?.rows.count == 5)
        await pause(300)
        editor?.edit(2, 2)
        for c in "abc" { key(String(c)) }
        key("\r", 36)
        await pause(300)
        await expect(store.problem?.contains("whole number") == true, "a value of the wrong type is refused: \(store.problem ?? "nothing")")
        store.problem = nil
        await pause(300)
        editor?.grid?.onEdit?(4, 5, nil)
        await pause(300)
        try shoot("14-editing", window)
        let name = { try await store.read("FIND name, since IN customers WHERE id IN (2, 5) ORDER BY id").rows }
        check(try await name()[0][0] == .text("Globex") && store.drafts == [.collection("customers")], "nothing is saved yet")
        store.page = .query(1)
        await pause(200)
        store.page = .collection("customers")
        await pause(200)
        check(store.drafts == [.collection("customers")], "edits survive a change of tab")
        await until((customers()?.delegate as? Grid.Coordinator)?.grid?.rows.count == 5)
        await shortcut(window, "s", 1, .command)
        await until(store.drafts.isEmpty)
        let saved = try await name(), tier = try await store.read("FIND tier IN customers WHERE id = 4").rows[0][0]
        check(saved[0][0] == .text("Globex Ltd") && saved[1][1] == .null && tier == .int(7) && store.drafts.isEmpty, "⌘S saves every edit: \(saved)")

        let q = store.newQuery()
        await pause()
        await until(typing(window))
        for c in "FIND RECORDS IN cust" { key(String(c)) }
        await pause(300)
        try shoot("38-suggest", window)
        key("\t", 48)
        await pause(300)
        await expect(q.text == "FIND RECORDS IN customers ", "Tab completes a name: \(q.text)")
        await shortcut(window, "\u{F708}", 96, .function)
        await pause()
        await expect(q.tables.first?.rows.count == 5 && sales.tables.count == 2, "F5 runs the editor in view only")
        q.text = "\n RECALL *;\nFIND id IN orders WHERE ~ 1"
        await q.run(q.text)
        await pause()
        await expect(q.mark.map { (q.text as NSString).substring(from: $0) } == "~ 1", "the error is marked where it is")
        try shoot("39-error", window)
        await q.run("BEGIN; INSERT INTO regions {id: 9, name: \"New\"}")
        await sales.run("FIND id IN regions")
        check(sales.tables[0].rows.count == 3, "one editor does not see another's transaction")
        store.close(tab: .query(q.number))
        await pause(300)
        check(try await store.read("FIND id IN regions").rows.count == 3, "closing an editor rolls its transaction back")
        check(await store.change("INSERT INTO regions {id: 8, name: \"South\"}"), "and lets others write")
        store.page = .collection("customers")

        // Another program writes, and the app shows it without being asked.
        let was = store.stale.count, dir = store.directory!
        let p = Process()
        p.executableURL = Store.cli
        p.arguments = ["-db", dir.path, "-c", "UPDATE customers SET active = FALSE WHERE id = 1; REMEMBER acme.mood = \"tense\" AS INFERENCE DERIVED FROM k1; REVISE k1 TO 0.04"]
        p.standardOutput = FileHandle.nullDevice
        try p.run()
        await pause(2500)
        await expect(store.stale.count == was + 1, "a change by another program appears by itself (\(was) then \(store.stale.count))")
        let quiet = store.revision
        await pause(2500)
        check(store.revision == quiet, "nothing reloads while nothing changes")
    }

    /// Following references, filtering, looking at values, stopping, saving and importing.
    static func more(_ store: Store, _ window: NSWindow, _ shoot: (String, NSWindow) throws -> Void) async throws {
        func find<V: NSView>(_ type: V.Type, in v: NSView?) -> [V] {
            guard let v, !v.isHiddenOrHasHiddenAncestor else { return [] }
            return ((v as? V).map { [$0] } ?? []) + v.subviews.flatMap { find(type, in: $0) }
        }
        func table(_ column: String) -> CopyingTable? {
            find(CopyingTable.self, in: window.contentView).first { ($0.delegate as? Grid.Coordinator)?.grid?.columns.contains(column) == true }
        }
        func grid(_ column: String) -> Grid.Coordinator? { table(column)?.delegate as? Grid.Coordinator }
        func press(_ code: UInt16, _ s: String) {
            window.sendEvent(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: window.windowNumber, context: nil,
                                              characters: s, charactersIgnoringModifiers: s, isARepeat: false, keyCode: code)!)
        }

        store.page = .collection("orders")
        await pause()
        func arrows() -> [NSButton] { find(NSButton.self, in: table("total")).filter { $0.superview is GridCell } }
        await expect(arrows().count == 6 && grid("total")?.grid?.rows.count == 6, "every reference has an arrow (\(arrows().count))")
        try shoot("15-references", window)
        if arrows().count > 2 { arrows()[2].performClick(nil) }
        await pause()
        await expect(store.page == .collection("customers") && grid("tier")?.grid?.rows.map { $0[0] } == [.int(2)], "an arrow opens the record it refers to: \(store.looks["customers"]?.clause ?? "")")
        let back = grid("tier")?.grid?.actions?(0, 0).first { $0.title.hasPrefix("Rows That Refer") }?.children
        check(back?.map(\.title) == ["orders by customer"], "a record offers what refers to it: \(back?.map(\.title) ?? [])")
        back?.first?.run()
        await pause()
        await expect(store.page == .collection("orders") && grid("total")?.grid?.rows.map { $0[0] } == [.int(3), .int(6)], "and shows it")
        store.followBack(); store.followBack()
        await pause()
        await expect(store.page == .collection("orders") && grid("total")?.grid?.rows.count == 6 && store.cameFrom.isEmpty, "going back undoes both steps")

        store.page = .collection("customers")
        store.looks["customers"] = nil
        func names() -> [String] { grid("tier")?.grid?.rows.map { $0[1].display } ?? [] }
        await until(names().count == 5)
        func filter(_ row: Int, _ column: Int, _ title: String) { grid("tier")?.grid?.actions?(row, column).first?.children.first { $0.title == title }?.run() }
        filter(1, 4, "Is true")
        await until(names().count < 5 && names().first == "Globex Ltd")
        filter(0, 1, "Is Not Globex Ltd")
        await expect(names() == ["U", "Hooli"] && store.looks["customers"]?.filters.count == 2, "filters add up: \(names())")
        store.viewingValue = false
        window.makeFirstResponder(table("tier"))
        table("tier")?.selectRowIndexes([0], byExtendingSelection: false)
        press(124, "\u{F703}"); press(49, " ")
        await pause()
        await expect(store.viewingValue && grid("tier")?.grid?.focus?.wrappedValue == Cell(row: 0, column: 1), "the arrow keys choose a cell, and Space shows its value")
        press(125, "\u{F701}")
        await pause(300)
        await expect(grid("tier")?.grid?.focus?.wrappedValue == Cell(row: 1, column: 1), "the choice moves down with the row")
        try shoot("16-filters-value", window)
        store.viewingValue = false
        if let x = table("tier")?.tableColumns.last { x.width = 213 }
        check(store.widths["customers"]?["since"] == 213, "a column's width is remembered")

        let q = store.newQuery("RECALL *;")
        // Slow because of the reading. Many quick statements would time how fast their results are listed.
        await store.change("CREATE COLLECTION big WITH SCHEMA { id: INT PRIMARY KEY, name: TEXT }", quiet: true)
        let big = store.collections.first { $0.name == "big" }!
        _ = await store.add((0..<20_000).map { [.int($0), .text("Name \($0)")] }, to: "big", fields: big.fields) { _ in true }
        let long = Task { await q.run(String(repeating: "FIND COUNT(*) IN big WHERE name CONTAINS \"zz\";", count: 5000)) }
        await pause(700)
        await expect(q.running, "a long query is running")
        try shoot("17-running", window)
        let asked = Date()
        q.stop()
        await long.value
        let took = Date().timeIntervalSince(asked)
        check(q.error?.contains("stopped") == true && took < 2 && store.phase == .open, "Stop stops it in \(String(format: "%.1f", took)) s: \(q.error ?? "it finished")")
        let wait = Task { try await store.read(String(repeating: "FIND COUNT(*) IN big WHERE name CONTAINS \"zz\";", count: 5000)) }
        await pause(1500)
        await expect(store.slow, "a page that waits long says so")
        store.stop()
        let ended = await wait.result
        if case .failure(let e) = ended { check(e.localizedDescription.contains("stopped") && !store.slow, "and can be stopped: \(e.localizedDescription), slow \(store.slow)") } else { check(false, "it finished before it was stopped") }

        await store.change("DROP COLLECTION big", quiet: true)
        store.save(q, as: "Everything known")
        q.text += " -- more"
        check(q.unsaved && store.title(.query(q.number)) == "Everything known", "a saved query names its tab, and notices changes")
        store.close(tab: .query(q.number))
        store.open(saved: store.saved[0])
        guard case .query(let n) = store.page, let opened = store.queries[n] else { check(false, "it opens again"); return }
        check(opened.text == "RECALL *;" && !opened.unsaved, "it opens again as it was saved")
        let file = FileManager.default.temporaryDirectory.appendingPathComponent("aurex-\(UUID().uuidString).aql")
        defer { try? FileManager.default.removeItem(at: file) }
        opened.text = "INSPECT AGENTS;"
        store.write(opened, file)
        check(try String(contentsOf: file, encoding: .utf8) == "INSPECT AGENTS;" && opened.title == file.lastPathComponent && !opened.unsaved, "a query is saved to a file")
        store.close(tab: .query(n))

        let c = store.collections.first { $0.name == "regions" }!
        let was = try await store.read("FIND id IN regions").rows.count
        let some = (100..<20_100).map { [Value.int(Int64($0)), .text("Place \($0)")] }
        let clash = await store.add(some + [some[0]], to: "regions", fields: c.fields) { _ in true }
        check(try await store.read("FIND COUNT(*) IN regions").rows[0][0] == .int(Int64(was)) && clash != nil, "an import with a clash adds nothing: \(clash ?? "")")
        let halted = await store.add(some, to: "regions", fields: c.fields) { $0 < 2000 }
        check(try await store.read("FIND COUNT(*) IN regions").rows[0][0] == .int(Int64(was)), "nor does one that is cancelled: \(halted ?? "")")
        let start = Date()
        let failed = await store.add(some, to: "regions", fields: c.fields) { _ in true }
        let spent = Date().timeIntervalSince(start), now = try await store.read("FIND COUNT(*) IN regions").rows[0][0]
        check(failed == nil && now == .int(Int64(was + 20_000)), String(format: "20,000 rows are added in %.1f s", spent))
        await store.change("REMOVE FROM regions WHERE id >= 100", quiet: true)
        store.looks["customers"] = nil
    }

    /// Adding and deleting rows, reading views, and what the query editor offers.
    static func rows(_ store: Store, _ window: NSWindow, _ shoot: (String, NSWindow) throws -> Void) async throws {
        func find<V: NSView>(_ type: V.Type, in v: NSView?) -> [V] {
            guard let v, !v.isHiddenOrHasHiddenAncestor else { return [] }
            return ((v as? V).map { [$0] } ?? []) + v.subviews.flatMap { find(type, in: $0) }
        }
        func table(_ column: String) -> CopyingTable? {
            find(CopyingTable.self, in: window.contentView).first { ($0.delegate as? Grid.Coordinator)?.grid.map { column == "name" ? $0.columns == ["id", "name"] : $0.columns.contains(column) } == true }
        }
        func grid(_ column: String) -> Grid? { (table(column)?.delegate as? Grid.Coordinator)?.grid }
        func key(_ s: String, _ code: UInt16 = 0) {
            window.sendEvent(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: window.windowNumber, context: nil,
                                              characters: s, charactersIgnoringModifiers: s, isARepeat: false, keyCode: code)!)
        }
        func stored() async throws -> [String] { try await store.read("FIND name IN regions ORDER BY id").rows.map { $0[0].display } }

        await store.change("REMOVE FROM regions WHERE id = 8", quiet: true)
        store.newQuery("FIND")
        await pause()
        await until(typing(window))
        store.page = .collection("regions")
        await until(grid("name")?.columns.count == 2 && grid("name")?.rows.count == 3)
        await expect(!typing(window), "an editor that is not shown lets go of the keyboard")
        store.widths["regions"] = nil
        let before = try await stored()
        await shortcut(window, "i", 34, .command)
        await until(typing(window))
        key("5"); key("\t", 48)
        await pause(300)
        for c in "Coast" { key(String(c)) }
        key("\r", 36)
        await expect(grid("name")?.rows.last == [.int(5), .text("Coast")] && grid("name")?.added == [3], "a new row is typed into the grid: \(grid("name")?.rows.last.map { $0.map(\.display) } ?? [])")
        table("name")?.selectRowIndexes([2], byExtendingSelection: false)
        await pause(200)
        window.makeFirstResponder(table("name"))
        key("\u{7F}", 51)
        await expect(grid("name")?.removed == [2], "Delete marks a row")
        await pause(200)
        try shoot("45-pending", window)
        check(try await stored() == before && store.drafts == [.collection("regions")], "nothing is saved yet")
        key("\u{7F}", 51)
        await expect(grid("name")?.removed == [], "and again takes that back")
        await pause(200)
        // Row 3 has customers, so deleting it is refused, and then nothing at all is saved.
        key("\u{7F}", 51)
        await until(grid("name")?.removed == [2])
        func confirm() async {
            await shortcut(window, "s", 1, .command)
            await until(window.attachedSheet != nil)
            find(NSButton.self, in: window.attachedSheet?.contentView).first { $0.title == "Save and Delete" }?.performClick(nil)
            await until(window.attachedSheet == nil || store.problem != nil)
        }
        await confirm()
        await expect(store.problem != nil, "a refused deletion is reported: \(store.problem ?? "nothing")")
        store.problem = nil
        await until(window.attachedSheet == nil)
        check(try await stored() == before && grid("name")?.rows.count == 4, "saving is all or nothing, and the changes stay")
        await until(grid("name")?.removed == [2])
        window.makeFirstResponder(table("name"))
        key("\u{7F}", 51)
        await until(grid("name")?.removed == [])
        await shortcut(window, "s", 1, .command)
        try await expect(try await stored() == before + ["Coast"] && store.drafts.isEmpty, "the new row is saved")
        await until(grid("name")?.added == [] && grid("name")?.rows.count == 4)
        table("name")?.selectRowIndexes([3], byExtendingSelection: false)
        await pause(200)
        window.makeFirstResponder(table("name"))
        key("\u{7F}", 51)
        await until(grid("name")?.removed == [3])
        await confirm()
        try await expect(try await stored() == before && store.drafts.isEmpty, "and deleted again, once confirmed")
        await until(window.attachedSheet == nil)
        await expect(store.counts["regions"] == 3 && store.counts["orders"] == 6, "the sidebar counts rows: \(store.counts)")

        check(await store.change("CREATE VIEW paid AS SELECT id, total FROM orders WHERE paid = TRUE"), "a view is made: \(store.problem ?? "")")
        store.page = .view("paid")
        await expect(grid("total")?.rows.count == 4, "a view shows its rows (\(grid("total")?.rows.count ?? -1))")
        grid("total")?.onSort?("total", false)
        await expect(grid("total")?.rows.first?.last == .int(120000) && grid("total")?.rows.last?.last == .int(8000), "and sorts them: \(grid("total")?.rows.map { $0[1].display } ?? [])")
        await pause(200)
        try shoot("46-view", window)
        await store.change("DROP VIEW paid", quiet: true)
        await expect(!store.tabs.contains(.view("paid")) && store.views.isEmpty, "its tab closes with it")

        let q = store.newQuery("FIND id IN customers;\nFIND id, total IN orders ORDER BY id;\n")
        await until(typing(window))
        (window.firstResponder as? NSTextView)?.setSelectedRange(NSRange(location: 30, length: 0))
        await pause(300)
        await shortcut(window, "\r", 36, [.command, .shift])
        await expect(q.tables.count == 1 && q.tables[0].columns == ["id", "total"], "⇧⌘↩ runs the statement the cursor is in: \(q.tables.map(\.columns))")
        await until(grid("total") != nil)
        grid("total")?.onSort?("total", true)
        await expect(grid("total")?.rows.first?.last == .int(8000) && q.tables[0].rows[0][0] == .int(1), "results sort without running again")
        try shoot("47-sorted", window)
        store.keep(tab: .collection("regions"))
        let from = store.page, all = store.tabs.count
        for _ in 0..<all { store.step(1) }
        check(store.page == from, "stepping through the tabs comes round again")
        store.close(tab: .query(q.number))
        store.close(tab: .collection("regions"))
        await store.change("INSERT INTO regions {id: 8, name: \"South\"}", quiet: true)
    }

    /// Editing records on a branch, by typing into the grid, and merging it.
    static func branching(_ store: Store, _ window: NSWindow, _ shoot: (String, NSWindow) throws -> Void) async throws {
        func find<V: NSView>(_ type: V.Type, in v: NSView?) -> [V] {
            guard let v, !v.isHiddenOrHasHiddenAncestor else { return [] }
            return ((v as? V).map { [$0] } ?? []) + v.subviews.flatMap { find(type, in: $0) }
        }
        func grid() -> Grid.Coordinator? {
            find(CopyingTable.self, in: window.contentView).first { ($0.delegate as? Grid.Coordinator)?.grid?.columns.contains("tier") == true }?.delegate as? Grid.Coordinator
        }
        func key(_ s: String, _ code: UInt16 = 0) {
            window.sendEvent(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: [], timestamp: 0, windowNumber: window.windowNumber, context: nil,
                                              characters: s, charactersIgnoringModifiers: s, isARepeat: false, keyCode: code)!)
        }
        func press() {
            _ = window.performKeyEquivalent(with: NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: .command, timestamp: 0, windowNumber: window.windowNumber,
                                                                   context: nil, characters: "s", charactersIgnoringModifiers: "s", isARepeat: false, keyCode: 1)!)
        }
        func save() async { await shortcut(window, "s", 1, .command) }
        func type(_ row: Int, _ text: String) async {
            await until(grid()?.edit(row, 1) == true)
            await pause(200)
            await until(typing(window))
            for c in text { key(String(c)) }
            key("\r", 36)
            await until(shown(row) == text)
        }
        func shown(_ row: Int) -> String {
            guard let rows = grid()?.grid?.rows, row < rows.count else { return "nothing" }
            return rows[row][1].display
        }
        func stored(_ row: Int) async throws -> String { try await store.read("FIND name IN customers ORDER BY id").rows[row][0].display }

        store.page = .collection("customers")
        await pause()
        let before = try await stored(0)
        check(await store.change("BRANCH trial"), "a branch is made")
        await store.followPages()
        await pause()
        await expect(store.branch == "trial" && shown(0) == before, "it starts with the same records: \(shown(0))")
        await type(0, "Only Here")
        await save()
        await pause()
        try await expect(try await stored(0) == "Only Here" && store.drafts.isEmpty, "a cell typed on a branch is saved: \(shown(0))")
        try shoot("43-branch-editing", window)
        await type(1, "Not Yet")
        await expect(shown(1) == "Not Yet" && !store.drafts.isEmpty, "another is typed, and not saved")
        await store.use(branch: "main")
        await pause()
        let second = try await stored(1)
        await until(shown(0) == before && shown(1) == second)
        check(shown(0) == before && shown(1) == second && second != "Not Yet", "main shows neither: \(shown(0)), \(shown(1))")
        try shoot("44-branch-elsewhere", window)
        press()
        await pause(1000)
        check(try await stored(1) == second, "saving on main does not save what was typed on the branch")
        await type(2, "Mainly")
        await save()
        await pause()
        try await expect(try await stored(2) == "Mainly" && !store.drafts.isEmpty, "main saves its own edit, and the branch keeps its own")
        await store.use(branch: "trial")
        await pause()
        await expect(shown(1) == "Not Yet" && shown(2) != "Mainly", "back on the branch, what was typed is still there: \(shown(1)), \(shown(2))")
        await save()
        await pause()
        try await expect(try await stored(1) == "Not Yet" && store.drafts.isEmpty, "and can be saved there")
        check(await store.change("INSERT INTO customers { id: 77, name: \"Branched\", tier: 1 }; REMOVE FROM customers WHERE id = 77"), "rows are added and deleted on it")
        await store.use(branch: "main")
        check(await store.change("MERGE trial"), "it is merged: \(store.problem ?? "no conflict")")
        await store.followPages()
        await pause()
        await expect(shown(0) == "Only Here" && shown(1) == "Not Yet" && shown(2) == "Mainly", "main has the edits of both: \(shown(0)), \(shown(1)), \(shown(2))")
    }

    /// Closing the database and opening it again.
    static func again(_ store: Store, _ db: URL) async throws {
        let q = store.newQuery("FIND id\n  IN customers -- not run")
        store.follow(to: "customers", [.equal("tier", .int(2))])
        store.keep(tab: .collection("customers"))
        let (tabs, looks, widths) = (store.tabs, store.looks, store.widths)
        store.close()
        check(store.phase == .closed && store.tabs == [.overview] && store.saved.isEmpty, "closing leaves nothing behind")
        await store.open(db)
        check(store.tabs == tabs && store.page == .collection("customers"), "the same tabs open again: \(store.tabs.map(store.title))")
        check(store.queries[q.number]?.text == q.text, "with the text that was in them")
        check(store.looks == looks && store.widths == widths && store.saved.count == 1, "and the same filters, widths and saved queries")
        check(store.newQuery().number > q.number, "new tabs get new numbers")
    }

    /// Changes made through the app, and how the two sessions affect each other.
    static func actions(_ store: Store, _ sales: QueryTab, _ window: NSWindow, _ shoot: (String, NSWindow) throws -> Void) async throws {
        func count(_ aql: String) async throws -> Int { try await store.read(aql).rows.count }

        check(await store.change("RECONCILE acme.headcount PREFER k3"), "a conflict is settled")
        check(store.disputed.isEmpty, "no conflicts are left")
        let later = store.stale.first { $0.waitsFor != nil }
        check(later != nil, "a decision waits for what it rests on")
        for _ in 0..<5 { if let c = store.stale.first(where: { $0.waitsFor == nil }) { await store.change("VALIDATE \(c.id)") } }
        check(store.stale.isEmpty, "stale claims are settled in the order offered")
        await store.use(branch: "pessimistic")
        await sales.run("REMEMBER from_query.x = 1")
        check(store.branch == "pessimistic" && sales.error == nil, "the query page follows a change of branch")
        await sales.run("USE BRANCH main; USE AGENT analyst")
        check(store.branch == "main" && store.agent == "analyst", "the pages follow the query page")
        check(try await count("RECALL from_query") == 0, "the claim stayed on its branch")

        await sales.run("BEGIN; REMEMBER in_transaction.x = 1")
        check(sales.inTransaction, "a transaction is open")
        check(try await count("RECALL in_transaction") == 0, "the pages do not see it")
        check(!(await store.change("REMEMBER y.z = 1")) && store.problem != nil, "the pages do not write meanwhile")
        store.problem = nil
        await sales.run("COMMIT")
        check(!sales.inTransaction, "it is committed")
        check(try await count("RECALL in_transaction") == 1, "and then seen")
        await sales.run("BEGIN CONCURRENT; REMEMBER beside.x = 1")
        check(sales.inTransaction && !sales.blocking, "a concurrent transaction is open")
        check(await store.change("REMEMBER beside.y = 1"), "the pages write meanwhile")
        await sales.run("COMMIT")
        check(try await count("RECALL beside") == 2 && !sales.inTransaction, "and both are saved")

        await store.change("CREATE COLLECTION many WITH SCHEMA { id: INT PRIMARY KEY, kind: INT }; INSERT INTO many " + (0..<3000).map { "{id: \($0), kind: \($0 % 100)}" }.joined(separator: ", "), quiet: true)
        _ = try await store.read("FIND RECORDS IN many WHERE kind = 7")
        let advised = try await store.read("INSPECT ADVICE").records
        check(advised.contains { $0.text("index").contains("many (kind)") && $0.int("records read") >= 3000 }, "a missing index is advised")
        store.page = .health
        await pause()
        try shoot("43-advice", window)
        await store.change("DROP COLLECTION many", quiet: true)

        check(!(await store.change("REMOVE FROM regions WHERE id = 1")) && store.problem?.isEmpty == false, "a refusal is reported: \(store.problem ?? "")")
        store.problem = nil
        check(await store.change("MERGE pessimistic PREFER BRANCH"), "a branch is merged")
        await store.followPages()
        check(store.openBranches.map(\.name) == ["main"], "and closed")
        store.page = .collection("orders")
        check(await store.change("DROP COLLECTION orders"), "a collection is dropped")
        check(!store.tabs.contains(.collection("orders")) && store.page != .collection("orders"), "its tab closes")
        check(await store.change("UPDATE customers SET tier = 3 WHERE id = 1"), "a record is changed")
        check(store.phase == .open, "the database is still open")
    }
}
