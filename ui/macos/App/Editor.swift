import SwiftUI

/// A plain-text editor that colours AQL. The standard one would turn quotes into
/// typographic ones, which AQL does not accept.
struct Editor: NSViewRepresentable {
    @Binding var text: String
    /// Receives a way to get the selected text.
    var selected: Binding<String>
    /// Names to suggest besides AQL's own words.
    var names: [String] = []
    /// Where an error is.
    var mark: Int?
    var suggestions: Binding<[String]> = .constant([])
    /// The line and column of the cursor, for people.
    var caret: Binding<String> = .constant("")
    /// Where the cursor is, in UTF-16 units.
    var place: Binding<Int> = .constant(0)
    var editable = true

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    func makeNSView(context: Context) -> NSScrollView {
        let scroll = NSTextView.scrollableTextView(), v = scroll.documentView as! NSTextView
        v.delegate = context.coordinator
        v.isRichText = false
        v.allowsUndo = true
        v.usesFindBar = true
        v.font = Coordinator.font
        v.textContainerInset = NSSize(width: 8, height: 10)
        v.isAutomaticQuoteSubstitutionEnabled = false
        v.isAutomaticDashSubstitutionEnabled = false
        v.isAutomaticTextReplacementEnabled = false
        v.isAutomaticSpellingCorrectionEnabled = false
        v.isContinuousSpellCheckingEnabled = false
        v.setAccessibilityLabel("AQL statements")
        v.isEditable = editable
        v.string = text
        context.coordinator.colour(v)
        scroll.verticalRulerView = LineNumbers(v)
        scroll.hasVerticalRuler = true
        scroll.rulersVisible = true
        if editable { Self.focus(v, context.coordinator) }
        return scroll
    }

    /// Gives an editor the keyboard once it is in a window, which can take a moment.
    private static func focus(_ v: NSTextView, _ c: Coordinator, tries: Int = 40) {
        DispatchQueue.main.asyncAfter(deadline: .now() + (tries == 40 ? 0 : 0.05)) { [weak v] in
            guard let v, c.shown != false else { return }
            if let w = v.window { w.makeFirstResponder(v) } else if tries > 0 { focus(v, c, tries: tries - 1) }
        }
    }

    func updateNSView(_ scroll: NSScrollView, context: Context) {
        context.coordinator.parent = self
        let v = scroll.documentView as! NSTextView
        if v.string != text {
            v.string = text
            context.coordinator.colour(v)
            scroll.verticalRulerView?.needsDisplay = true
        }
        // An editor in a tab that is not shown must not take what is typed.
        let c = context.coordinator, shown = context.environment.tabActive
        if editable, let was = c.shown, was != shown {
            if shown { Self.focus(v, c) } else if v.window?.firstResponder === v { DispatchQueue.main.async { if v.window?.firstResponder === v { v.window?.makeFirstResponder(nil) } } }
        }
        c.shown = shown
        if context.coordinator.marked != mark { context.coordinator.show(mark, in: v) }
    }

    @MainActor final class Coordinator: NSObject, NSTextViewDelegate {
        static let font = NSFont.monospacedSystemFont(ofSize: 12.5, weight: .regular)
        var parent: Editor
        var marked: Int?
        var shown: Bool?
        private var later: Task<Void, Never>?
        init(_ p: Editor) { parent = p }

        /// Underlines the word at the error and brings it into view.
        func show(_ at: Int?, in v: NSTextView) {
            marked = at
            guard let m = v.layoutManager else { return }
            let s = v.string as NSString, all = NSRange(location: 0, length: s.length)
            m.removeTemporaryAttribute(.underlineStyle, forCharacterRange: all)
            m.removeTemporaryAttribute(.backgroundColor, forCharacterRange: all)
            guard let at, s.length > 0 else { return }
            // An error at the end marks the last character.
            var r = NSRange(location: min(at, s.length - 1), length: 1)
            let word = s.rangeOfCharacter(from: .whitespacesAndNewlines, range: NSRange(location: r.location, length: s.length - r.location))
            r.length = max(1, (word.location == NSNotFound ? s.length : word.location) - r.location)
            m.addTemporaryAttributes([.underlineStyle: NSUnderlineStyle.thick.rawValue, .underlineColor: NSColor.systemRed,
                                      .backgroundColor: NSColor.systemRed.withAlphaComponent(0.2)], forCharacterRange: r)
            v.scrollRangeToVisible(r)
        }

        /// The unfinished word before the cursor, unless it is inside text or a comment.
        private func partial(_ v: NSTextView) -> NSRange? {
            let at = v.selectedRange()
            guard at.length == 0, at.location > 0 else { return nil }
            let s = v.string as NSString
            if at.location < s.length, Self.letter(s.character(at: at.location)) { return nil }
            var start = at.location
            while start > 0, Self.letter(s.character(at: start - 1)) { start -= 1 }
            guard at.location - start >= 2 else { return nil }
            if let c = v.textStorage?.attribute(.foregroundColor, at: start, effectiveRange: nil) as? NSColor, c == .systemRed || c == .secondaryLabelColor { return nil }
            return NSRange(location: start, length: at.location - start)
        }

        private static func letter(_ c: unichar) -> Bool { c == 95 || (c < 128 && isalnum(Int32(c)) != 0) }

        func suggest(_ v: NSTextView) {
            var out: [String] = []
            if let r = partial(v) {
                let typed = (v.string as NSString).substring(with: r)
                let known = parent.names.filter { $0.lowercased().hasPrefix(typed.lowercased()) } + AQL.words.filter { $0.hasPrefix(typed.uppercased()) }
                if !known.contains(where: { $0.lowercased() == typed.lowercased() }) { out = Array(known.prefix(6)) }
            }
            if parent.suggestions.wrappedValue != out { DispatchQueue.main.async { self.parent.suggestions.wrappedValue = out } }
        }

        func textView(_ v: NSTextView, doCommandBy s: Selector) -> Bool {
            guard s == #selector(NSResponder.insertTab), let first = parent.suggestions.wrappedValue.first, let r = partial(v),
                  first.lowercased().hasPrefix((v.string as NSString).substring(with: r).lowercased()) else { return false }
            v.insertText(first + " ", replacementRange: r)
            return true
        }

        func textDidChange(_ n: Notification) {
            guard let v = n.object as? NSTextView else { return }
            parent.text = v.string
            // Colouring starts from the beginning, so for a long text it waits for a pause.
            later?.cancel()
            if v.string.utf16.count < 10_000 { colour(v) } else {
                later = Task { [weak self, weak v] in
                    try? await Task.sleep(nanoseconds: 300_000_000)
                    if !Task.isCancelled, let v { self?.colour(v) }
                }
            }
            if marked != nil { show(nil, in: v) }
            suggest(v)
        }

        func textViewDidChangeSelection(_ n: Notification) {
            guard let v = n.object as? NSTextView else { return }
            suggest(v)
            v.enclosingScrollView?.verticalRulerView?.needsDisplay = true
            let all = v.string as NSString, here = v.selectedRange().location
            let start = all.lineRange(for: NSRange(location: here, length: 0)).location
            let at = "Ln \(all.lines(before: start)), Col \(all.substring(with: NSRange(location: start, length: here - start)).count + 1)"
            let s = all.substring(with: v.selectedRange())
            DispatchQueue.main.async {
                if self.parent.selected.wrappedValue != s { self.parent.selected.wrappedValue = s }
                if self.parent.place.wrappedValue != here { self.parent.place.wrappedValue = here }
                if self.parent.caret.wrappedValue != at { self.parent.caret.wrappedValue = at }
            }
        }

        /// Comments and text first, so that words inside them are not coloured.
        private static let pattern = try! NSRegularExpression(
            pattern: #"(--[^\n]*|/\*[\s\S]*?(?:\*/|$))|("(?:[^"]|"")*"?|'(?:[^']|'')*'?)|\b("# + AQL.words.joined(separator: "|") + #")\b|\b(\d+(?:\.\d+)?|[kt]\d+)\b"#,
            options: .caseInsensitive)

        func colour(_ v: NSTextView) {
            guard let s = v.textStorage, s.length < 200_000 else { return }
            let all = NSRange(location: 0, length: s.length)
            s.beginEditing()
            s.setAttributes([.font: Self.font, .foregroundColor: NSColor.textColor], range: all)
            Self.pattern.enumerateMatches(in: s.string, range: all) { m, _, _ in
                guard let m else { return }
                for (i, c) in [NSColor.secondaryLabelColor, .systemRed, .systemIndigo, .systemTeal].enumerated()
                where m.range(at: i + 1).location != NSNotFound {
                    s.addAttribute(.foregroundColor, value: c, range: m.range)
                }
            }
            s.endEditing()
        }
    }
}

private extension NSString {
    /// The number of the line that starts here, counting from 1.
    func lines(before start: Int) -> Int {
        substring(to: start).utf8.reduce(1) { $1 == 10 ? $0 + 1 : $0 }
    }
}

/// Line numbers beside a text view.
final class LineNumbers: NSRulerView {
    private weak var text: NSTextView?

    init(_ v: NSTextView) {
        text = v
        super.init(scrollView: v.enclosingScrollView, orientation: .verticalRuler)
        clientView = v
        ruleThickness = 36
        clipsToBounds = true
        v.enclosingScrollView?.contentView.postsBoundsChangedNotifications = true
        NotificationCenter.default.addObserver(self, selector: #selector(moved), name: NSView.boundsDidChangeNotification, object: v.enclosingScrollView?.contentView)
        NotificationCenter.default.addObserver(self, selector: #selector(moved), name: NSText.didChangeNotification, object: v)
    }
    required init(coder: NSCoder) { fatalError("not used") }
    @objc private func moved() { needsDisplay = true }

    override func draw(_ dirty: NSRect) { drawHashMarksAndLabels(in: dirty) }

    override func drawHashMarksAndLabels(in rect: NSRect) {
        guard let text, let m = text.layoutManager, let c = text.textContainer else { return }
        NSColor.controlBackgroundColor.setFill()
        bounds.fill()
        NSColor.separatorColor.setFill()
        NSRect(x: bounds.maxX - 1, y: bounds.minY, width: 1, height: bounds.height).fill()
        let s = text.string as NSString, seen = m.characterRange(forGlyphRange: m.glyphRange(forBoundingRect: text.visibleRect, in: c), actualGlyphRange: nil)
        let style: [NSAttributedString.Key: Any] = [.font: NSFont.monospacedDigitSystemFont(ofSize: 10.5, weight: .regular), .foregroundColor: NSColor.tertiaryLabelColor]
        let top = convert(NSPoint.zero, from: text).y + text.textContainerOrigin.y
        func label(_ n: Int, _ y: CGFloat, _ h: CGFloat) {
            let t = NSAttributedString(string: String(n), attributes: style), size = t.size()
            t.draw(at: NSPoint(x: bounds.maxX - size.width - 7, y: top + y + (h - size.height) / 2))
        }
        var at = s.lineRange(for: NSRange(location: min(seen.location, s.length), length: 0)).location
        var line = s.lines(before: at)
        while at < s.length && at <= NSMaxRange(seen) {
            let r = m.lineFragmentRect(forGlyphAt: m.glyphIndexForCharacter(at: at), effectiveRange: nil)
            label(line, r.minY, r.height)
            at = NSMaxRange(s.lineRange(for: NSRange(location: at, length: 0)))
            line += 1
        }
        if at >= s.length, s.length == 0 || s.hasSuffix("\n") {
            label(line, m.extraLineFragmentRect.minY, max(m.extraLineFragmentRect.height, 15))
        }
    }
}
