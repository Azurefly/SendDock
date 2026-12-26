import AppKit
import Foundation
// Render the same short, original paper-plane path as web/public/mark.svg.
let directory = URL(fileURLWithPath: CommandLine.arguments[1], isDirectory: true)
try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
func blue(_ hex: Int) -> NSColor {
    NSColor(srgbRed: CGFloat(hex >> 16) / 255, green: CGFloat((hex >> 8) & 255) / 255,
        blue: CGFloat(hex & 255) / 255, alpha: 1)
}
func polygon(_ points: [(CGFloat, CGFloat)], _ color: NSColor) {
    let p = NSBezierPath()
    p.move(to: NSPoint(x: points[0].0, y: points[0].1))
    for (x, y) in points.dropFirst() {p.line(to: NSPoint(x:x,y:y))}
    p.close()
    color.setFill()
    p.fill()
}
for size in [16,32,128,256,512] {
    for scale in [1,2] {
        let dim = size * scale
        let image = NSBitmapImageRep(bitmapDataPlanes:nil, pixelsWide:dim,pixelsHigh:dim,
            bitsPerSample:8,samplesPerPixel:4,hasAlpha:true,isPlanar:false,colorSpaceName:.deviceRGB,
            bytesPerRow:0,bitsPerPixel:0)!
        let c=NSGraphicsContext(bitmapImageRep:image)!
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current=c
        let ctx=c.cgContext
        ctx.translateBy(x:0,y:CGFloat(dim))
        ctx.scaleBy(x:CGFloat(dim)/76,y:-CGFloat(dim)/76)
        ctx.translateBy(x:6,y:6)
        let rect=NSBezierPath(roundedRect:NSRect(x:1,y:1,width:62,height:62),xRadius:15,yRadius:15)
        ctx.saveGState()
        ctx.setShadow(offset: CGSize(width:0,height:-1), blur:2, color:blue(0x193EAC).withAlphaComponent(0.35).cgColor)
        blue(0x2E5DE9).setFill()
        rect.fill()
        ctx.restoreGState()
        NSGradient(starting:blue(0x568FFF), ending:blue(0x2045E0))?.draw(in:rect,angle:65)
        let flight=NSBezierPath()
        flight.move(to:CGPoint(x:11,y:29))
        flight.line(to:CGPoint(x:51,y:12))
        flight.curve(to:CGPoint(x:52.7,y:13.9),controlPoint1:CGPoint(x:52.4,y:11.4),controlPoint2:CGPoint(x:53.2,y:12.3))
        flight.line(to:CGPoint(x:41.5,y:51))
        flight.curve(to:CGPoint(x:38.9,y:51.8),controlPoint1:CGPoint(x:41.1,y:52.3),controlPoint2:CGPoint(x:40,y:52.6))
        for (x,y) in [(28.0,43.4),(22.0,48.5),(22.4,35.9),(11.0,31.0)] {flight.line(to:CGPoint(x:x,y:y))}
        flight.curve(to:CGPoint(x:11,y:29),controlPoint1:CGPoint(x:10,y:30.5),controlPoint2:CGPoint(x:10,y:29.5))
        NSColor.white.setFill()
        flight.fill()
        polygon([(22,48.5),(22.4,35.9),(47,18),(28,40.5),(28.1,43.4)],blue(0xA6CCFF))
        polygon([(22,48.5),(28,40.5),(30.9,42.5)],blue(0x4E78F0))
        NSGraphicsContext.restoreGraphicsState()
        let name="icon_\(size)x\(size)" + (scale==2 ? "@2x":"")+".png"
        try image.representation(using:.png,properties:[:])!.write(to:directory.appendingPathComponent(name))
    }
}
