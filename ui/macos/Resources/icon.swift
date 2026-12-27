// Draws the app icon: an amber claim and the three things that rest on it.
import AppKit

let out = URL(fileURLWithPath: CommandLine.arguments[1])
try! FileManager.default.createDirectory(at: out, withIntermediateDirectories: true)
for points in [16, 32, 128, 256, 512] {
    for scale in [1, 2] {
        let n = points * scale, k = CGFloat(n) / 1024
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: n, pixelsHigh: n, bitsPerSample: 8, samplesPerPixel: 4,
                                   hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
        let plate = NSBezierPath(roundedRect: NSRect(x: 100 * k, y: 100 * k, width: 824 * k, height: 824 * k), xRadius: 186 * k, yRadius: 186 * k)
        NSGradient(starting: NSColor(red: 0.13, green: 0.17, blue: 0.29, alpha: 1), ending: NSColor(red: 0.05, green: 0.07, blue: 0.14, alpha: 1))!.draw(in: plate, angle: -90)
        let root = CGPoint(x: 512, y: 660), rest = [CGPoint(x: 290, y: 360), CGPoint(x: 512, y: 310), CGPoint(x: 734, y: 360)]
        NSColor(white: 1, alpha: 0.55).setStroke()
        for p in rest {
            let l = NSBezierPath()
            l.lineWidth = 26 * k
            l.move(to: CGPoint(x: root.x * k, y: root.y * k)); l.line(to: CGPoint(x: p.x * k, y: p.y * k)); l.stroke()
        }
        func dot(_ p: CGPoint, _ r: CGFloat, _ c: NSColor) {
            c.setFill()
            NSBezierPath(ovalIn: NSRect(x: (p.x - r) * k, y: (p.y - r) * k, width: 2 * r * k, height: 2 * r * k)).fill()
        }
        for p in rest { dot(p, 72, NSColor(red: 0.80, green: 0.86, blue: 0.96, alpha: 1)) }
        dot(root, 128, NSColor(red: 0.98, green: 0.71, blue: 0.24, alpha: 1))
        NSGraphicsContext.restoreGraphicsState()
        try! rep.representation(using: .png, properties: [:])!.write(to: out.appendingPathComponent("icon_\(points)x\(points)\(scale == 2 ? "@2x" : "").png"))
    }
}
