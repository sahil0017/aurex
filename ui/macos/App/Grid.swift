import SwiftUI

/// A cell, by its place in the rows shown.
struct Cell: Hashable { var row, column: Int }

/// Something to offer in a cell's menu.
struct GridAction {
    var title: String
    var run: () -> Void = {}
    var children: [GridAction] = []
}

/// A dense table for any number of rows and any columns, with cells that can be edited.
struct Grid: NSViewRepresentable {
    var columns: [String]
    var rows: [[Value]]
    /// Shown after each column's name.
    var types: [String] = []
    var keys: Set<String> = []
    var selection: Binding<IndexSet>?
    /// The number before the first row. Nil hides the numbers.
    var numbersFrom: Int? = 0
    var sortable: Set<String> = []
    var onSort: ((String, Bool) -> Void)?
    var onOpen: ((Int) -> Void)?
    /// Columns whose cells are edited by double-clicking.
    var editable: Set<String> = []
    /// Cells with changes that are not saved yet, as "row column".
    var changed: Set<String> = []
    /// Rows that are not saved yet, and rows that saving will delete.
    var added: Set<Int> = []
    var removed: Set<Int> = []
    /// What identifies each row, if not its primary key.
    var ids: [[Value]]?
    /// A cell to start editing at once.
    var begin: Binding<Cell?>?
    /// The Delete key.
    var onDelete: (() -> Void)?
    /// Receives what was typed, or nil to leave the cell without a value.
    var onEdit: ((Int, Int, String?) -> Void)?
    /// The cell last clicked or reached with the arrow keys.
    var focus: Binding<Cell?>?
    /// Columns that refer to another collection, whose cells have an arrow to follow.
    var links: Set<String> = []
    var onFollow: ((Int, Int) -> Void)?
    var actions: ((Int, Int) -> [GridAction])?
    var sorted: (field: String, ascending: Bool)?
    /// Widths the user gave to columns.
    var widths: [String: Double] = [:]
    var onWidth: ((String, Double) -> Void)?
    var onPaste: ((String) -> Void)?
    /// The space bar.
    var onInspect: (() -> Void)?
    static let font = NSFont.monospacedSystemFont(ofSize: 12, weight: .regular)

    func makeCoordinator() -> Coordinator { Coordinator() }

    func makeNSView(context: Context) -> NSScrollView {
        let table = CopyingTable(), c = context.coordinator
        table.style = .plain
        table.gridStyleMask = [.solidVerticalGridLineMask]
        table.gridColor = .gray.withAlphaComponent(0.2)
        table.intercellSpacing = .zero
        table.usesAlternatingRowBackgroundColors = true
        table.columnAutoresizingStyle = .noColumnAutoresizing
        table.rowHeight = 22
        table.allowsMultipleSelection = true
        table.dataSource = c
        table.delegate = c
        table.target = c
        table.doubleAction = #selector(Coordinator.open)
        table.action = #selector(Coordinator.clicked)
        table.copyText = { [weak c] in c?.copied($0) ?? "" }
        table.onKey = { [weak c] in c?.key($0) ?? false }
        table.onPaste = { [weak c] in c?.grid?.onPaste?($0) }
        let menu = NSMenu()
        menu.delegate = c
        table.menu = menu
        c.table = table
        let scroll = NSScrollView()
        scroll.documentView = table
        scroll.hasVerticalScroller = true
        scroll.hasHorizontalScroller = true
        scroll.autohidesScrollers = true
        return scroll
    }

    func updateNSView(_ scroll: NSScrollView, context: Context) {
        let c = context.coordinator, table = scroll.documentView as! NSTableView
        let old = c.grid
        c.grid = self
        c.updating = true
        defer { c.updating = false }
        let rebuilt = old?.columns != columns || old?.types != types || old?.keys != keys || (old?.numbersFrom == nil) != (numbersFrom == nil)
        if rebuilt {
            for x in table.tableColumns { table.removeTableColumn(x) }
            if numbersFrom != nil {
                let x = NSTableColumn(identifier: .init("#"))
                (x.title, x.width, x.minWidth, x.maxWidth) = ("", 44, 30, 80)
                table.addTableColumn(x)
            }
            for (i, name) in columns.enumerated() {
                let x = NSTableColumn(identifier: .init(String(i)))
                x.title = name
                let cell = Heading(textCell: name)
                (cell.attributedStringValue, cell.alignment) = (heading(i), isNumber(i) ? .right : .left)
                x.headerCell = cell
                x.headerToolTip = i < types.count ? "\(name): \(types[i])" : name
                (x.minWidth, x.maxWidth) = (40, 2000)
                if sortable.contains(name) { x.sortDescriptorPrototype = NSSortDescriptor(key: name, ascending: true) }
                table.addTableColumn(x)
            }
        }
        if rebuilt || old?.rows.isEmpty == true && !rows.isEmpty {
            for x in table.tableColumns {
                guard let i = Int(x.identifier.rawValue) else { continue }
                x.width = widths[columns[i]].map { CGFloat($0) } ?? width(i)
                x.headerCell.alignment = isNumber(i) ? .right : .left
                c.given[i] = x.width
            }
        }
        if let sorted, sortable.contains(sorted.field) {
            let want = NSSortDescriptor(key: sorted.field, ascending: sorted.ascending)
            if table.sortDescriptors.first != want { table.sortDescriptors = [want] }
        } else if onSort != nil, !table.sortDescriptors.isEmpty { table.sortDescriptors = [] }
        (table as? CopyingTable)?.mayPaste = onPaste != nil
        // Reloading would throw away what is being typed.
        if rebuilt || old?.rows != rows || old?.changed != changed || old?.added != added || old?.removed != removed || old?.numbersFrom != numbersFrom {
            if c.isEditing && !rebuilt { c.reloadLater = true } else { table.reloadData() }
        }
        c.showFocus(focus?.wrappedValue)
        if let want = selection?.wrappedValue, table.selectedRowIndexes != want {
            table.selectRowIndexes(want.filteredIndexSet { $0 < rows.count }, byExtendingSelection: false)
        }
        if begin?.wrappedValue == nil { c.begun = nil }
        // Once, though this may be called again before the request is withdrawn.
        if let at = begin?.wrappedValue, at.row < rows.count, c.begun != at {
            c.begun = at
            DispatchQueue.main.async {
                begin?.wrappedValue = nil
                table.scrollRowToVisible(at.row)
                c.edit(at.row, at.column)
            }
        }
    }

    /// Whether a column's values, and so its heading, are at the right.
    private func isNumber(_ i: Int) -> Bool {
        if i < types.count { return types[i] == "INT" || types[i] == "FLOAT" }
        return rows.first { i < $0.count && $0[i] != .null }?[i].isNumber ?? false
    }

    private func heading(_ i: Int) -> NSAttributedString {
        let out = NSMutableAttributedString()
        if keys.contains(columns[i]), let key = NSImage(systemSymbolName: "key.fill", accessibilityDescription: "primary key")?
            .withSymbolConfiguration(.init(pointSize: 8, weight: .regular).applying(.init(paletteColors: [.systemOrange]))) {
            let a = NSTextAttachment()
            a.image = key
            out.append(NSAttributedString(attachment: a))
            out.append(NSAttributedString(string: " "))
        }
        out.append(NSAttributedString(string: columns[i], attributes: [.font: NSFont.systemFont(ofSize: 11, weight: .semibold), .foregroundColor: NSColor.labelColor]))
        if i < types.count {
            out.append(NSAttributedString(string: "  " + types[i].lowercased(), attributes: [.font: NSFont.systemFont(ofSize: 10), .foregroundColor: NSColor.tertiaryLabelColor]))
        }
        return out
    }

    /// Every cell of a new row can be edited, even its key.
    func mayEdit(_ row: Int, _ column: Int) -> Bool {
        onEdit != nil && !removed.contains(row) && (added.contains(row) || editable.contains(columns[column]))
    }

    /// Wide enough for the first rows, within reason.
    private func width(_ i: Int) -> CGFloat {
        let longest = rows.prefix(60).map { i < $0.count ? $0[i].display.shortTimes.prefix(130).count : 0 }.max() ?? 0
        return min(max(ceil(CGFloat(longest) * Self.font.maximumAdvancement.width) + 20, heading(i).size().width + 32, 56) + (links.contains(columns[i]) ? 18 : 0), columns[i] == "step" ? 900 : 400)
    }

    @MainActor final class Coordinator: NSObject, NSTableViewDataSource, NSTableViewDelegate, NSTextFieldDelegate, NSMenuDelegate {
        var grid: Grid?
        var updating = false
        /// The widths columns were given here. The table reports these too, once it has
        /// rounded them to the pixels of the screen, but they are not the user's choice.
        var given: [Int: CGFloat] = [:]
        weak var table: CopyingTable?
        private var editing: (row: Int, column: Int, before: String, key: [Value])?
        var isEditing: Bool { editing != nil }
        /// New rows arrived while a cell was being edited.
        var reloadLater = false
        /// The cell that editing was last asked to begin in.
        var begun: Cell?

        /// What identifies a row, however far others move it.
        private func key(_ row: Int) -> [Value] {
            guard let grid, row < grid.rows.count else { return [] }
            if let ids = grid.ids { return row < ids.count ? ids[row] : [] }
            return grid.columns.indices.filter { grid.keys.contains(grid.columns[$0]) }.map { grid.rows[row][$0] }
        }

        func numberOfRows(in t: NSTableView) -> Int { grid?.rows.count ?? 0 }

        func tableView(_ t: NSTableView, viewFor column: NSTableColumn?, row: Int) -> NSView? {
            guard let grid, let column, row < grid.rows.count else { return nil }
            let id = NSUserInterfaceItemIdentifier("cell")
            let cell = t.makeView(withIdentifier: id, owner: nil) as? GridCell ?? {
                let v = GridCell(), f = NSTextField(labelWithString: "")
                f.lineBreakMode = .byTruncatingTail
                f.cell?.usesSingleLineMode = true
                f.translatesAutoresizingMaskIntoConstraints = false
                v.addSubview(f)
                v.textField = f
                v.identifier = id
                v.wantsLayer = true
                v.arrow.target = self
                v.arrow.action = #selector(follow)
                v.addSubview(v.arrow)
                v.room = f.trailingAnchor.constraint(equalTo: v.trailingAnchor, constant: -5)
                NSLayoutConstraint.activate([
                    v.room, v.arrow.trailingAnchor.constraint(equalTo: v.trailingAnchor, constant: -3), v.arrow.centerYAnchor.constraint(equalTo: v.centerYAnchor),
                    v.arrow.widthAnchor.constraint(equalToConstant: 14),
                    f.leadingAnchor.constraint(equalTo: v.leadingAnchor, constant: 5),
                    f.centerYAnchor.constraint(equalTo: v.centerYAnchor),
                ])
                return v
            }()
            let f = cell.textField!
            f.isEditable = false
            f.delegate = self
            cell.layer?.backgroundColor = nil
            cell.layer?.borderWidth = 0
            cell.link = false
            guard let i = Int(column.identifier.rawValue) else {
                f.stringValue = String((grid.numbersFrom ?? 0) + row + 1)
                (f.font, f.textColor, f.alignment, f.toolTip) = (.monospacedDigitSystemFont(ofSize: 10, weight: .regular), .tertiaryLabelColor, .right, nil)
                cell.layer?.backgroundColor = NSColor.quaternaryLabelColor.withAlphaComponent(0.06).cgColor
                if grid.added.contains(row) { (f.stringValue, f.textColor) = ("+", .systemGreen) }
                if grid.removed.contains(row) { (f.stringValue, f.textColor) = ("−", .systemRed) }
                return cell
            }
            guard i < grid.rows[row].count else { return nil }
            let value = grid.rows[row][i]
            // Line breaks would show only the first line.
            f.stringValue = value == .null ? "NULL" : String(value.display.prefix(500)).shortTimes.replacingOccurrences(of: "\n", with: " ⏎ ")
            f.textColor = value == .null ? .tertiaryLabelColor : colour(grid.columns[i], value)
            f.alignment = value.isNumber ? .right : .left
            f.font = value == .null ? .systemFont(ofSize: 10) : Grid.font
            if grid.removed.contains(row) {
                let side = NSMutableParagraphStyle()
                side.alignment = f.alignment
                f.attributedStringValue = NSAttributedString(string: f.stringValue, attributes: [.strikethroughStyle: NSUnderlineStyle.single.rawValue, .paragraphStyle: side, .font: f.font!, .foregroundColor: NSColor.secondaryLabelColor])
                cell.layer?.backgroundColor = NSColor.systemRed.withAlphaComponent(0.16).cgColor
            } else if grid.added.contains(row) { cell.layer?.backgroundColor = NSColor.systemGreen.withAlphaComponent(0.14).cgColor }
            f.toolTip = value.display.count > 40 ? String(value.display.prefix(2000)) : nil
            cell.link = value != .null && grid.links.contains(grid.columns[i])
            if focus == Cell(row: row, column: i) { ring(cell) }
            if grid.changed.contains("\(row) \(i)") { cell.layer?.backgroundColor = NSColor.systemYellow.withAlphaComponent(0.28).cgColor }
            return cell
        }

        // MARK: The focused cell

        private var focus: Cell?

        private func ring(_ v: NSView) {
            v.layer?.borderWidth = 2
            v.effectiveAppearance.performAsCurrentDrawingAppearance { v.layer?.borderColor = NSColor.controlAccentColor.cgColor }
        }

        /// Only the borders change, so that a cell being edited is left alone.
        func showFocus(_ now: Cell?) {
            guard now != focus, let table else { return }
            func view(_ c: Cell) -> NSView? {
                guard c.row < table.numberOfRows, let at = table.tableColumns.firstIndex(where: { $0.identifier.rawValue == String(c.column) }) else { return nil }
                return table.view(atColumn: at, row: c.row, makeIfNecessary: false)
            }
            if let focus { view(focus)?.layer?.borderWidth = 0 }
            focus = now
            if let now, let v = view(now) { ring(v) }
        }

        private func move(to c: Cell) {
            grid?.focus?.wrappedValue = c
            showFocus(c)
            if let table, let at = table.tableColumns.firstIndex(where: { $0.identifier.rawValue == String(c.column) }) { table.scrollColumnToVisible(at) }
        }

        @objc func clicked(_ t: NSTableView) {
            guard grid?.focus != nil, t.clickedRow >= 0, t.clickedColumn >= 0, let i = Int(t.tableColumns[t.clickedColumn].identifier.rawValue) else { return }
            move(to: Cell(row: t.clickedRow, column: i))
        }

        /// Whether the key was used.
        func key(_ code: UInt16) -> Bool {
            if code == 51 || code == 117, let delete = grid?.onDelete { delete(); return true }
            guard let grid, grid.focus != nil else { return false }
            let at = grid.focus?.wrappedValue ?? table.flatMap { $0.selectedRow >= 0 ? Cell(row: $0.selectedRow, column: 0) : nil }
            guard let at, at.row < grid.rows.count, at.column < grid.columns.count else { return false }
            switch code {
            case 123: move(to: Cell(row: at.row, column: max(0, at.column - 1)))
            case 124: move(to: Cell(row: at.row, column: min(grid.columns.count - 1, at.column + 1)))
            case 36: return edit(at.row, at.column)
            case 49 where grid.onInspect != nil: grid.onInspect?()
            default: return false
            }
            return true
        }

        @objc private func follow(_ b: NSButton) {
            guard let table else { return }
            let row = table.row(for: b), at = table.column(for: b)
            if row >= 0, at >= 0, let i = Int(table.tableColumns[at].identifier.rawValue) { grid?.onFollow?(row, i) }
        }

        func tableViewColumnDidResize(_ n: Notification) {
            guard !updating, let grid, let x = n.userInfo?["NSTableColumn"] as? NSTableColumn, let i = Int(x.identifier.rawValue), i < grid.columns.count, abs((given[i] ?? 0) - x.width) >= 1 else { return }
            given[i] = x.width
            grid.onWidth?(grid.columns[i], Double(x.width))
        }

        private func colour(_ column: String, _ v: Value) -> NSColor {
            guard column == "state", case .text(let s) = v else { return .labelColor }
            switch s.prefix(while: { $0 != ":" }) {
            case "stale", "disputed": return .systemOrange
            case "invalidated", "expired": return .systemRed
            default: return .labelColor
            }
        }

        func tableViewSelectionDidChange(_ n: Notification) {
            guard !updating, let t = n.object as? NSTableView else { return }
            grid?.selection?.wrappedValue = t.selectedRowIndexes
            // The arrow keys move the row; the column stays.
            if grid?.focus != nil, t.selectedRowIndexes.count == 1, let f = focus, f.row != t.selectedRow { move(to: Cell(row: t.selectedRow, column: f.column)) }
        }

        func tableView(_ t: NSTableView, sortDescriptorsDidChange old: [NSSortDescriptor]) {
            guard !updating, let s = t.sortDescriptors.first, let key = s.key else { return }
            grid?.onSort?(key, s.ascending)
        }

        @objc func open(_ t: NSTableView) {
            guard t.clickedRow >= 0 else { return }
            if t.clickedColumn >= 0, let i = Int(t.tableColumns[t.clickedColumn].identifier.rawValue), edit(t.clickedRow, i) { return }
            grid?.onOpen?(t.clickedRow)
        }

        /// Starts editing a cell with its whole value, not the shortened one shown.
        @discardableResult
        func edit(_ row: Int, _ i: Int) -> Bool {
            guard let table, grid?.mayEdit(row, i) == true else { return false }
            // Finish with any other cell first, or its text would be taken for this one's.
            // That may load the rows again, so the cell is looked for afterwards.
            if editing != nil { table.window?.makeFirstResponder(table) }
            guard let grid, row < grid.rows.count,
                  let at = table.tableColumns.firstIndex(where: { $0.identifier.rawValue == String(i) }),
                  let f = (table.view(atColumn: at, row: row, makeIfNecessary: true) as? NSTableCellView)?.textField else { return false }
            let value = grid.rows[row][i].display
            editing = (row, i, value, key(row))
            f.stringValue = value
            f.textColor = .labelColor
            f.font = Grid.font
            f.isEditable = true
            table.window?.makeFirstResponder(f)
            return true
        }

        func controlTextDidEndEditing(_ n: Notification) {
            guard let e = editing, let f = n.object as? NSTextField else { return }
            editing = nil
            f.isEditable = false
            let movement = n.userInfo?["NSTextMovement"] as? Int
            if movement != NSTextMovement.cancel.rawValue && f.stringValue != e.before {
                // Rows may have come or gone meanwhile. The edit belongs to its record.
                if key(e.row) == e.key { grid?.onEdit?(e.row, e.column, f.stringValue) }
                else if let now = grid?.rows.indices.first(where: { key($0) == e.key }) { grid?.onEdit?(now, e.column, f.stringValue) }
                else { NSSound.beep() }
            }
            guard let table else { return }
            if reloadLater { reloadLater = false; table.reloadData() }
            else if let column = table.tableColumns.firstIndex(where: { $0.identifier.rawValue == String(e.column) }) {
                table.reloadData(forRowIndexes: [e.row], columnIndexes: [column])
            }
            // Tab goes on to the next cell that can be edited.
            if movement == NSTextMovement.tab.rawValue, let grid, let next = grid.columns.indices.first(where: { $0 > e.column && grid.mayEdit(e.row, $0) }) {
                DispatchQueue.main.async { self.edit(e.row, next) }
            } else { DispatchQueue.main.async { if self.editing == nil, table.window?.firstResponder is NSWindow { table.window?.makeFirstResponder(table) } } }
        }

        func control(_ c: NSControl, textView: NSTextView, doCommandBy s: Selector) -> Bool {
            guard s == #selector(NSResponder.cancelOperation), let e = editing else { return false }
            // Unchanged text is not an edit.
            (c as? NSTextField)?.stringValue = e.before
            table?.window?.makeFirstResponder(table)
            return true
        }

        func menuNeedsUpdate(_ menu: NSMenu) {
            menu.removeAllItems()
            guard let grid, let table, table.clickedRow >= 0 else { return }
            menu.addItem(withTitle: "Copy Rows", action: #selector(CopyingTable.copy(_:)), keyEquivalent: "")
            guard table.clickedColumn >= 0, let i = Int(table.tableColumns[table.clickedColumn].identifier.rawValue) else { return }
            func add(_ title: String, _ action: Selector) {
                let x = menu.addItem(withTitle: title, action: action, keyEquivalent: "")
                x.target = self
                x.representedObject = [table.clickedRow, i]
            }
            add("Copy Cell", #selector(copyCell))
            if grid.mayEdit(table.clickedRow, i) {
                menu.addItem(.separator())
                add("Edit Cell", #selector(editCell))
                add("Set to Null", #selector(clearCell))
            }
            for a in grid.actions?(table.clickedRow, i) ?? [] { menu.addItem(ActionItem(a)) }
        }

        @objc private func copyCell(_ x: NSMenuItem) {
            guard let at = x.representedObject as? [Int], let v = grid?.rows[at[0]][at[1]] else { return }
            NSPasteboard.general.clearContents()
            NSPasteboard.general.setString(v.display, forType: .string)
        }
        @objc private func editCell(_ x: NSMenuItem) { if let at = x.representedObject as? [Int] { edit(at[0], at[1]) } }
        @objc private func clearCell(_ x: NSMenuItem) { if let at = x.representedObject as? [Int] { grid?.onEdit?(at[0], at[1], nil) } }

        /// Tab-separated with a heading, which spreadsheets accept.
        func copied(_ rows: IndexSet) -> String {
            guard let grid else { return "" }
            let clean = { (s: String) in s.replacingOccurrences(of: "[\t\n\r]", with: " ", options: .regularExpression) }
            let lines = rows.filter { $0 < grid.rows.count }.map { grid.rows[$0].map { clean($0.display) }.joined(separator: "\t") }
            return ([grid.columns.map(clean).joined(separator: "\t")] + lines).joined(separator: "\n")
        }
    }
}

/// A cell with room for an arrow that follows a reference.
final class GridCell: NSTableCellView {
    var room = NSLayoutConstraint()
    let arrow: NSButton = {
        let b = NSButton(image: NSImage(systemSymbolName: "arrow.up.right.square", accessibilityDescription: "Go to the row it refers to")!, target: nil, action: nil)
        b.isBordered = false
        b.contentTintColor = .controlAccentColor
        b.toolTip = "Go to the row it refers to"
        b.refusesFirstResponder = true
        b.translatesAutoresizingMaskIntoConstraints = false
        return b
    }()
    var link = false { didSet { arrow.isHidden = !link; room.constant = link ? -19 : -5 } }
}

/// A heading with room around it, over its values, and an arrow if it is sorted by.
final class Heading: NSTableHeaderCell {
    override func drawInterior(withFrame f: NSRect, in v: NSView) {
        var sorted: NSSortDescriptor?
        if let t = (v as? NSTableHeaderView)?.tableView, let s = t.sortDescriptors.first, let at = t.tableColumns.first(where: { $0.headerCell === self }), at.sortDescriptorPrototype?.key == s.key { sorted = s }
        let text = attributedStringValue, size = text.size(), mark: CGFloat = sorted == nil ? 0 : 12
        let x = alignment == .right ? max(f.minX + 6, f.maxX - 6 - mark - size.width) : f.minX + 6
        text.draw(with: NSRect(x: x, y: f.midY - size.height / 2, width: max(0, f.maxX - x - 4 - mark), height: size.height), options: [.usesLineFragmentOrigin, .truncatesLastVisibleLine])
        if let sorted, let i = NSImage(systemSymbolName: sorted.ascending ? "chevron.up" : "chevron.down", accessibilityDescription: sorted.ascending ? "ascending" : "descending")?
            .withSymbolConfiguration(.init(pointSize: 8, weight: .bold).applying(.init(paletteColors: [.secondaryLabelColor]))) {
            i.draw(in: NSRect(x: min(x + size.width + 4, f.maxX - 14), y: f.midY - i.size.height / 2, width: i.size.width, height: i.size.height), from: .zero, operation: .sourceOver, fraction: 1, respectFlipped: true, hints: nil)
        }
    }

    override func drawSortIndicator(withFrame f: NSRect, in v: NSView, ascending: Bool, priority: Int) {}
}

final class ActionItem: NSMenuItem {
    private var run: () -> Void = {}
    init(_ a: GridAction) {
        super.init(title: a.title, action: nil, keyEquivalent: "")
        run = a.run
        if a.children.isEmpty {
            (target, action) = (self, #selector(go))
        } else {
            submenu = NSMenu()
            for c in a.children { submenu?.addItem(ActionItem(c)) }
        }
    }
    required init(coder: NSCoder) { fatalError("not used") }
    @objc private func go() { run() }
}

final class CopyingTable: NSTableView {
    var copyText: ((IndexSet) -> String)?
    var onKey: ((UInt16) -> Bool)?
    var onPaste: ((String) -> Void)?
    var mayPaste = false

    override func keyDown(with e: NSEvent) {
        if e.modifierFlags.intersection([.command, .option, .control, .shift]).isEmpty, onKey?(e.keyCode) == true { return }
        super.keyDown(with: e)
    }

    @objc func paste(_ sender: Any?) {
        if let t = NSPasteboard.general.string(forType: .string), !t.isEmpty { onPaste?(t) }
    }

    override func validateUserInterfaceItem(_ x: NSValidatedUserInterfaceItem) -> Bool {
        x.action == #selector(paste(_:)) ? mayPaste && NSPasteboard.general.string(forType: .string) != nil : super.validateUserInterfaceItem(x)
    }

    /// Lines only where there are rows.
    override func drawGrid(inClipRect r: NSRect) {
        guard numberOfRows > 0 else { return }
        let end = rect(ofRow: numberOfRows - 1).maxY, wide = tableColumns.indices.last.map { rect(ofColumn: $0).maxX } ?? 0
        let used = r.intersection(NSRect(x: 0, y: 0, width: wide, height: end))
        guard !used.isEmpty else { return }
        NSGraphicsContext.saveGraphicsState()
        used.clip()
        super.drawGrid(inClipRect: used)
        NSGraphicsContext.restoreGraphicsState()
    }

    @objc func copy(_ sender: Any?) {
        let rows = clickedRow >= 0 && !selectedRowIndexes.contains(clickedRow) ? IndexSet(integer: clickedRow) : selectedRowIndexes
        guard !rows.isEmpty, let text = copyText?(rows) else { return }
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }
}
