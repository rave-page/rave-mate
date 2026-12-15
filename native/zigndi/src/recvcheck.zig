//! recvcheck.zig - diagnostic NDI receiver (`--recv-check <name> [frames]`): finds the source through
//! the same runtime, receives N frames as BGRA and reports resolution, fps, duplicate frames and the
//! mean colour of fixed probe regions. Against the test sender (--test-sender) the expected colours are
//! TL red, TR green, BL blue, BR white, C mid-grey 128, K black: proves orientation, channel order
//! and range end to end. OS-neutral (NDI API only).

const std = @import("std");
const ndi = @import("ndi.zig");
const clock = @import("clock.zig");

pub const Probe = struct { label: []const u8, fx: f32, fy: f32 };

/// probes: fractional centres; they match the test sender's patches (testsender.zig).
pub const probes = [_]Probe{
    .{ .label = "TL", .fx = 0.25, .fy = 0.25 },
    .{ .label = "TR", .fx = 0.75, .fy = 0.25 },
    .{ .label = "BL", .fx = 0.25, .fy = 0.75 },
    .{ .label = "BR", .fx = 0.75, .fy = 0.75 },
    .{ .label = "C", .fx = 0.5, .fy = 0.5 },
    .{ .label = "K", .fx = 0.5, .fy = 0.125 },
    .{ .label = "S", .fx = 0.5, .fy = 0.985 }, // alternating strip: black / yellow
};

pub const Rgb = struct { r: f32, g: f32, b: f32 };

/// meanBox averages a 16x16 box of a BGRA/BGRX frame centred at (fx, fy).
pub fn meanBox(p: [*]const u8, stride: usize, w: usize, h: usize, fx: f32, fy: f32) Rgb {
    const cx: usize = @intFromFloat(@as(f32, @floatFromInt(w)) * fx);
    const cy: usize = @intFromFloat(@as(f32, @floatFromInt(h)) * fy);
    const x0 = if (cx >= 8) cx - 8 else 0;
    const y0 = if (cy >= 8) cy - 8 else 0;
    var acc = [3]u64{ 0, 0, 0 };
    var n: u64 = 0;
    var y = y0;
    while (y < @min(h, y0 + 16)) : (y += 1) {
        var x = x0;
        while (x < @min(w, x0 + 16)) : (x += 1) {
            const px = p + y * stride + x * 4;
            acc[0] += px[2];
            acc[1] += px[1];
            acc[2] += px[0];
            n += 1;
        }
    }
    if (n == 0) return .{ .r = 0, .g = 0, .b = 0 };
    const nf: f32 = @floatFromInt(n);
    return .{ .r = @as(f32, @floatFromInt(acc[0])) / nf, .g = @as(f32, @floatFromInt(acc[1])) / nf, .b = @as(f32, @floatFromInt(acc[2])) / nf };
}

/// readSeq decodes the test sender's 16-bit frame counter (testsender.fillSeq band, rows 13/16..14/16).
pub fn readSeq(p: [*]const u8, stride: usize, w: usize, h: usize) u16 {
    var n: u16 = 0;
    const fy: f32 = 13.5 / 16.0;
    for (0..16) |i| {
        const fx = (@as(f32, @floatFromInt(i)) + 0.5) / 16.0;
        const m = meanBox(p, stride, w, h, fx, fy);
        n = (n << 1) | @intFromBool(m.g > 128);
    }
    return n;
}

fn sparseHash(p: [*]const u8, stride: usize, w: usize, h: usize) u64 {
    var hsh: u64 = 1469598103934665603;
    var y: usize = 0;
    while (y < h) : (y += h / 32 + 1) {
        var x: usize = 0;
        while (x < w * 4) : (x += ((w * 4) / 61) | 1) { // odd step: visits every channel
            hsh = (hsh ^ p[y * stride + x]) *% 1099511628211;
        }
    }
    return hsh;
}

/// run executes the check and prints one JSON report line. Returns a process exit code.
pub fn run(api: ndi.Api, want: []const u8, frames: u32, out: *std.Io.Writer) u8 {
    const fc = ndi.FindCreate{};
    const finder = api.find_create_v2(&fc) orelse {
        out.print("{{\"ev\":\"error\",\"code\":\"find_create\"}}\n", .{}) catch {};
        return 5;
    };
    defer api.find_destroy(finder);
    var src: ?ndi.Source = null;
    var name_buf: [512]u8 = undefined;
    const t0 = clock.nowNs();
    while (src == null and clock.nowNs() - t0 < 10 * std.time.ns_per_s) {
        _ = api.find_wait_for_sources(finder, 500);
        var n: u32 = 0;
        const list = api.find_get_current_sources(finder, &n) orelse continue;
        for (list[0..n]) |s| {
            const nm = std.mem.span(s.p_ndi_name orelse continue);
            // NDI names are "HOST (sender)": match the bracketed part exactly.
            const open = std.mem.indexOfScalar(u8, nm, '(') orelse continue;
            if (nm.len < open + 2 or nm[nm.len - 1] != ')') continue;
            if (!std.mem.eql(u8, nm[open + 1 .. nm.len - 1], want) and !std.mem.eql(u8, nm, want)) continue;
            const l = @min(nm.len, name_buf.len - 1);
            @memcpy(name_buf[0..l], nm[0..l]);
            name_buf[l] = 0;
            src = .{ .p_ndi_name = @ptrCast(&name_buf), .p_url_address = s.p_url_address };
            break;
        }
    }
    const s = src orelse {
        out.print("{{\"ev\":\"error\",\"code\":\"source_not_found\"}}\n", .{}) catch {};
        return 6;
    };
    const rc = ndi.RecvCreateV3{ .source_to_connect_to = s, .p_ndi_recv_name = "rave-mate-ndi recv-check" };
    const recv = api.recv_create_v3(&rc) orelse {
        out.print("{{\"ev\":\"error\",\"code\":\"recv_create\"}}\n", .{}) catch {};
        return 5;
    };
    defer api.recv_destroy(recv);

    var got: u32 = 0;
    var dups: u32 = 0;
    var strip_rep: u32 = 0; // test pattern: consecutive frames with the same strip colour = a repeat
    var last_strip = false;
    var last_hash: u64 = 0;
    var first_ns: u64 = 0;
    var last_ns: u64 = 0;
    var w: c_int = 0;
    var h: c_int = 0;
    var fourcc: u32 = 0;
    var fr_n: c_int = 0;
    var fr_d: c_int = 0;
    var has_meta = false;
    var last_seq: u16 = 0;
    var seq_dups: u32 = 0; // same counter twice in a row = a duplicate frame
    var seq_dropped: u64 = 0; // counter gaps = frames the chain skipped
    var means: [probes.len]Rgb = undefined;
    const deadline = clock.nowNs() + @max(20 * std.time.ns_per_s, @as(u64, frames) * 200 * std.time.ns_per_ms);
    while (got < frames and clock.nowNs() < deadline) {
        var vf: ndi.VideoFrameV2 = .{};
        const t = api.recv_capture_v2(recv, &vf, null, null, 1000);
        if (t != ndi.frame_type_video) continue;
        defer api.recv_free_video_v2(recv, &vf);
        const now = clock.nowNs();
        if (got == 0) first_ns = now;
        last_ns = now;
        w, h, fourcc, fr_n, fr_d = .{ vf.xres, vf.yres, vf.FourCC, vf.frame_rate_N, vf.frame_rate_D };
        has_meta = vf.p_metadata != null;
        const p = vf.p_data orelse continue;
        const st: usize = @intCast(vf.line_stride_in_bytes);
        const hs = sparseHash(p, st, @intCast(w), @intCast(h));
        if (got > 0 and hs == last_hash) dups += 1;
        last_hash = hs;
        const strip = meanBox(p, st, @intCast(w), @intCast(h), 0.5, 0.985).r > 128;
        if (got > 0 and strip == last_strip) strip_rep += 1;
        last_strip = strip;
        const sq = readSeq(p, st, @intCast(w), @intCast(h));
        if (got > 0) {
            const d = sq -% last_seq;
            if (d == 0) seq_dups += 1 else seq_dropped += d - 1;
        }
        last_seq = sq;
        if (got + 1 == frames or got % 8 == 0) {
            for (probes, 0..) |pr, i| means[i] = meanBox(p, st, @intCast(w), @intCast(h), pr.fx, pr.fy);
        }
        got += 1;
    }
    const span_s = @as(f64, @floatFromInt(last_ns - first_ns)) / 1e9;
    const fps = if (got > 1 and span_s > 0) @as(f64, @floatFromInt(got - 1)) / span_s else 0;
    out.print("{{\"ev\":\"recvcheck\",\"source\":\"{s}\",\"frames\":{d},\"w\":{d},\"h\":{d},\"fourcc\":\"{s}\",\"rate\":\"{d}/{d}\",\"fps\":{d:.2},\"dup_frames\":{d},\"strip_repeats\":{d},\"seq_dups\":{d},\"seq_dropped\":{d},\"has_meta\":{}", .{ std.mem.sliceTo(&name_buf, 0), got, w, h, std.mem.asBytes(&fourcc), fr_n, fr_d, fps, dups, strip_rep, seq_dups, seq_dropped, has_meta }) catch {};
    if (got > 0) for (probes, 0..) |pr, i| {
        out.print(",\"{s}\":[{d:.1},{d:.1},{d:.1}]", .{ pr.label, means[i].r, means[i].g, means[i].b }) catch {};
    };
    out.print("}}\n", .{}) catch {};
    out.flush() catch {};
    return if (got == frames) 0 else 7;
}

test "meanBox reads BGRA channel order" {
    var px: [32 * 32 * 4]u8 = undefined;
    var i: usize = 0;
    while (i < px.len) : (i += 4) {
        px[i] = 10; // B
        px[i + 1] = 20; // G
        px[i + 2] = 30; // R
        px[i + 3] = 255;
    }
    const m = meanBox(&px, 32 * 4, 32, 32, 0.5, 0.5);
    try std.testing.expectEqual(@as(f32, 30), m.r);
    try std.testing.expectEqual(@as(f32, 10), m.b);
}

test "frame counter band round-trips through readSeq" {
    const ts = @import("testsender.zig");
    const w = 256;
    const h = 256; // band 16 rows = the 16x16 probe box
    var px: [w * h * 4]u8 = @splat(0);
    const b = ts.seqRows(h);
    for ([_]u16{ 0, 1, 0x8001, 0xbeef, 0xffff }) |n| {
        ts.fillSeq(px[b.y0 * w * 4 .. b.y1 * w * 4], w, n);
        try std.testing.expectEqual(n, readSeq(&px, w * 4, w, h));
    }
}
