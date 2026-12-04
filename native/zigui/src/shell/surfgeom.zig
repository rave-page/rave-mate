//! surfgeom.zig - backend-neutral surface geometry: where a producer's picture lands inside its
//! element and what of it survives the scroll clip. Pure; shared by the Windows (DComp, surfsrc.zig)
//! and Linux (GTK, linsurf.zig) presenters so both crop identically.

const std = @import("std");

/// Blit is one copy, already clipped: the SOURCE box in producer pixels and the DESTINATION origin
/// relative to the visible rect.
pub const Blit = struct {
    sx: u32,
    sy: u32,
    sw: u32,
    sh: u32,
    dx: u32,
    dy: u32,
    /// covers = the copy fills the whole visible rect, so the letterbox clear can be skipped.
    covers: bool,
};

/// planBlit maps a source picture of (sw,sh) onto the element's FULL rect (fx,fy,fw,fh) and clips it
/// to the VISIBLE rect (vx,vy,vw,vh) - both in client device px, both reported by surfaces.js.
///
/// P2 sized content to the VISIBLE rect, which squashes a picture when the element is half scrolled
/// out. The picture is instead pinned to the FULL rect (centred, never scaled - the producer renders
/// at the size the consumer asks for) and the part outside the visible rect is not copied.
/// Scrolled out = CROPPED.
pub fn planBlit(sw: i64, sh: i64, fx: i64, fy: i64, fw: i64, fh: i64, vx: i64, vy: i64, vw: i64, vh: i64) ?Blit {
    if (sw <= 0 or sh <= 0 or vw <= 0 or vh <= 0) return null;
    // Centred in the full rect: exactly (fx,fy) when the producer honours `wants`; the centring only
    // matters between a resize and the producer's next frame, where a squash would otherwise appear.
    const px = fx + @divFloor(fw - sw, 2);
    const py = fy + @divFloor(fh - sh, 2);
    const l = @max(px, vx);
    const t = @max(py, vy);
    const r = @min(px + sw, vx + vw);
    const b = @min(py + sh, vy + vh);
    if (r <= l or b <= t) return null;
    return .{
        .sx = @intCast(l - px),
        .sy = @intCast(t - py),
        .sw = @intCast(r - l),
        .sh = @intCast(b - t),
        .dx = @intCast(l - vx),
        .dy = @intCast(t - vy),
        .covers = (r - l) == vw and (b - t) == vh,
    };
}

test "planBlit: exact fit covers the whole back buffer" {
    const b = planBlit(800, 600, 10, 20, 800, 600, 10, 20, 800, 600).?;
    try std.testing.expectEqual(@as(u32, 0), b.sx);
    try std.testing.expectEqual(@as(u32, 0), b.sy);
    try std.testing.expectEqual(@as(u32, 800), b.sw);
    try std.testing.expectEqual(@as(u32, 600), b.sh);
    try std.testing.expect(b.covers);
}

test "planBlit: scrolled half out CROPS, it does not squash" {
    const b = planBlit(800, 600, 0, -300, 800, 600, 0, 0, 800, 300).?;
    try std.testing.expectEqual(@as(u32, 300), b.sy);
    try std.testing.expectEqual(@as(u32, 300), b.sh);
    try std.testing.expectEqual(@as(u32, 800), b.sw);
    try std.testing.expectEqual(@as(u32, 0), b.dy);
    try std.testing.expect(b.covers);
}

test "planBlit: smaller picture letterboxes inside the full rect" {
    const b = planBlit(400, 200, 0, 0, 800, 600, 0, 0, 800, 600).?;
    try std.testing.expectEqual(@as(u32, 200), b.dx);
    try std.testing.expectEqual(@as(u32, 200), b.dy);
    try std.testing.expect(!b.covers);
}

test "planBlit: fully scrolled out yields nothing" {
    try std.testing.expect(planBlit(800, 600, 0, -900, 800, 600, 0, 0, 800, 300) == null);
    try std.testing.expect(planBlit(800, 600, 0, 0, 800, 600, 0, 0, 0, 0) == null);
}
