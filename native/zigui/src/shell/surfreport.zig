//! surfreport.zig - the page→child surface report (`{m:'s', v:[...], d:N}` from surfaces.js),
//! parsed into backend-neutral Reports. Pure; shared by winshell (DComp) and linshell (GTK) so both
//! read the reporter's wire identically.

const std = @import("std");

/// cap bounds the registry: 8 live surfaces, drop-NEWEST past that (§4.4). surfaces.js caps the wire
/// array at the same number.
pub const cap = 8;

/// Report is one `[data-surface]` element as the page measured it: rect in DEVICE px (the reporter
/// already multiplied by devicePixelRatio and intersected with every scroll clip), vis from the
/// IntersectionObserver + a live layout check.
pub const Report = struct {
    id: []const u8,
    x: f32,
    y: f32,
    w: f32,
    h: f32,
    /// fx/fy/fw/fh = the element's FULL rect, unclipped. A producer frame is pinned to it and
    /// CROPPED to x/y/w/h (surfgeom.planBlit).
    fx: f32,
    fy: f32,
    fw: f32,
    fh: f32,
    vis: bool,
    dpr: f32,
    /// color is 0xRRGGBB from `data-surface-color`, or null = derive one from the id hash.
    color: ?u32,
    /// clk_ms = the presentation clock (`data-surface-clock` element's currentTime, ms), null =
    /// free-run. clk_running=false = clock FROZEN at clk_ms (paused element).
    clk_ms: ?i64 = null,
    clk_running: bool = false,
};

const SurfRep = struct {
    id: []const u8 = "",
    x: f64 = 0,
    y: f64 = 0,
    w: f64 = 0,
    h: f64 = 0,
    fx: f64 = 0,
    fy: f64 = 0,
    fw: f64 = 0,
    fh: f64 = 0,
    vis: bool = false,
    dpr: f64 = 1,
    c: []const u8 = "", // data-surface-color, "" = derive from the id hash
    clk: f64 = -1, // seconds; < 0 = no clock element
    clkp: bool = false,
};
const SurfWire = struct { v: []const SurfRep = &.{}, d: u32 = 0 };

/// Parsed is a report batch: out[0..n] filled, dropped = elements the PAGE dropped past its cap.
pub const Parsed = struct { n: usize, dropped: u32 };

/// parse decodes one `{m:'s'}` message into out (ids borrow arena memory). null = malformed.
pub fn parse(arena: std.mem.Allocator, text: []const u8, out: *[cap]Report) ?Parsed {
    const m = std.json.parseFromSliceLeaky(SurfWire, arena, text, .{ .ignore_unknown_fields = true }) catch return null;
    var n: usize = 0;
    for (m.v) |r| {
        if (n >= out.len) break; // the reporter caps at the same number; m.d carries the overflow
        if (!std.math.isFinite(r.x) or !std.math.isFinite(r.y) or !std.math.isFinite(r.w) or !std.math.isFinite(r.h) or
            !std.math.isFinite(r.fx) or !std.math.isFinite(r.fy) or !std.math.isFinite(r.fw) or !std.math.isFinite(r.fh)) continue;
        out[n] = .{
            .id = r.id,
            .x = @floatCast(r.x),
            .y = @floatCast(r.y),
            .w = @floatCast(r.w),
            .h = @floatCast(r.h),
            .fx = @floatCast(r.fx),
            .fy = @floatCast(r.fy),
            .fw = @floatCast(r.fw),
            .fh = @floatCast(r.fh),
            .vis = r.vis,
            .dpr = if (r.dpr > 0 and std.math.isFinite(r.dpr)) @floatCast(r.dpr) else 1,
            .color = parseHexColor(r.c),
            .clk_ms = if (r.clk < 0 or !std.math.isFinite(r.clk)) null else @intFromFloat(r.clk * 1000.0),
            .clk_running = !r.clkp,
        };
        n += 1;
    }
    return .{ .n = n, .dropped = m.d };
}

/// parseHexColor reads "rrggbb" / "#rrggbb"; anything else = null (id-hash colour).
pub fn parseHexColor(s: []const u8) ?u32 {
    const t = if (s.len > 0 and s[0] == '#') s[1..] else s;
    if (t.len != 6) return null;
    return std.fmt.parseInt(u32, t, 16) catch null;
}

/// hashColor derives a vivid, stable colour from the surface id (FNV-1a → hue, full saturation).
/// A test surface is identifiable on sight without the daemon naming a colour.
pub fn hashColor(id: []const u8) u32 {
    var h: u32 = 2166136261;
    for (id) |b| {
        h ^= b;
        h *%= 16777619;
    }
    return hsvToRGB(@as(f32, @floatFromInt(h % 360)), 0.85, 1.0);
}

fn hsvToRGB(hdeg: f32, s: f32, v: f32) u32 {
    const c = v * s;
    const hp = hdeg / 60.0;
    const x = c * (1.0 - @abs(@mod(hp, 2.0) - 1.0));
    var rf: f32 = 0;
    var gf: f32 = 0;
    var bf: f32 = 0;
    const seg: u32 = @intFromFloat(hp);
    switch (seg) {
        0 => {
            rf = c;
            gf = x;
        },
        1 => {
            rf = x;
            gf = c;
        },
        2 => {
            gf = c;
            bf = x;
        },
        3 => {
            gf = x;
            bf = c;
        },
        4 => {
            rf = x;
            bf = c;
        },
        else => {
            rf = c;
            bf = x;
        },
    }
    const m = v - c;
    const r8: u32 = @intFromFloat(@min(255.0, (rf + m) * 255.0));
    const g8: u32 = @intFromFloat(@min(255.0, (gf + m) * 255.0));
    const b8: u32 = @intFromFloat(@min(255.0, (bf + m) * 255.0));
    return (r8 << 16) | (g8 << 8) | b8;
}

test "hashColor is stable and non-black" {
    const a = hashColor("editor-preview");
    try std.testing.expectEqual(a, hashColor("editor-preview"));
    try std.testing.expect(a != 0);
    try std.testing.expect(hashColor("a") != hashColor("b"));
}

test "parse: reporter wire to Reports" {
    var arena_state: std.heap.ArenaAllocator = .init(std.testing.allocator);
    defer arena_state.deinit();
    var out: [cap]Report = undefined;
    const p = parse(arena_state.allocator(),
        \\{"m":"s","v":[{"id":"a","x":10,"y":20,"w":300,"h":200,"fx":10,"fy":-40,"fw":300,"fh":260,"vis":true,"dpr":2,"c":"#ff0080","clk":1.5,"clkp":true},
        \\{"id":"b","x":0,"y":0,"w":0,"h":0,"vis":false,"c":"","clk":-1}],"d":3}
    , &out).?;
    try std.testing.expectEqual(@as(usize, 2), p.n);
    try std.testing.expectEqual(@as(u32, 3), p.dropped);
    try std.testing.expectEqualStrings("a", out[0].id);
    try std.testing.expectEqual(@as(f32, -40), out[0].fy);
    try std.testing.expectEqual(@as(f32, 2), out[0].dpr);
    try std.testing.expectEqual(@as(?u32, 0xff0080), out[0].color);
    try std.testing.expectEqual(@as(?i64, 1500), out[0].clk_ms);
    try std.testing.expect(!out[0].clk_running);
    try std.testing.expect(out[1].color == null and out[1].clk_ms == null and !out[1].vis);
    try std.testing.expect(parse(arena_state.allocator(), "nope", &out) == null);
}

test "parse: caps at 8 and skips non-finite rects" {
    var arena_state: std.heap.ArenaAllocator = .init(std.testing.allocator);
    defer arena_state.deinit();
    var b: std.ArrayList(u8) = .empty;
    defer b.deinit(std.testing.allocator);
    try b.appendSlice(std.testing.allocator, "{\"v\":[");
    for (0..10) |i| {
        if (i > 0) try b.append(std.testing.allocator, ',');
        try b.print(std.testing.allocator, "{{\"id\":\"s{d}\",\"w\":1,\"h\":1,\"vis\":true}}", .{i});
    }
    try b.appendSlice(std.testing.allocator, "],\"d\":0}");
    var out: [cap]Report = undefined;
    try std.testing.expectEqual(@as(usize, cap), parse(arena_state.allocator(), b.items, &out).?.n);
    try std.testing.expectEqual(@as(?u32, null), parseHexColor("12345"));
    try std.testing.expectEqual(@as(?u32, 0x0a0a0a), parseHexColor("0a0a0a"));
}
