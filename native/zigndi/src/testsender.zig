//! testsender.zig - DIAGNOSTIC Spout sender (`--test-sender <name> WxH@fps [seconds]`): pure D3D11
//! (keeper protocol: shared BGRA texture + registry + access mutex), known patches for --recv-check:
//! quadrants TL red / TR green / BL blue / BR white, centre square grey 128, black square at (0.5,
//! 0.125). Two frames alternate every tick (the bottom 1/16 toggles black/yellow), so every published
//! frame differs from the previous one: a receiver counting identical consecutive frames measures
//! duplicates/drops of the pacing chain. Unregisters on exit.

const std = @import("std");
const d3d = @import("d3d11");
const keeper = @import("keeper");
const si = @import("spoutinfo.zig");
const clock = @import("clock.zig");

extern "kernel32" fn CreateMutexA(?*anyopaque, i32, [*:0]const u8) callconv(.winapi) ?*anyopaque;
extern "kernel32" fn WaitForSingleObject(*anyopaque, u32) callconv(.winapi) u32;
extern "kernel32" fn ReleaseMutex(*anyopaque) callconv(.winapi) i32;
extern "kernel32" fn CloseHandle(*anyopaque) callconv(.winapi) i32;
extern "kernel32" fn CreateFileMappingA(*anyopaque, ?*anyopaque, u32, u32, u32, [*:0]const u8) callconv(.winapi) ?*anyopaque;
extern "kernel32" fn MapViewOfFile(*anyopaque, u32, u32, u32, usize) callconv(.winapi) ?[*]u8;
extern "kernel32" fn UnmapViewOfFile(*const anyopaque) callconv(.winapi) i32;
extern "d3d11" fn D3D11CreateDevice(?*anyopaque, u32, ?*anyopaque, u32, ?*const anyopaque, u32, u32, *?*d3d.ID3D11Device, ?*u32, *?*d3d.ID3D11DeviceContext) callconv(.winapi) d3d.HRESULT;

const INVALID: *anyopaque = @ptrFromInt(std.math.maxInt(usize));
const PAGE_READWRITE: u32 = 4;
const FILE_MAP_ALL_ACCESS: u32 = 0xF001F;

const IID_IDXGIResource = d3d.g(0x035f3ab4, 0x482e, 0x4e50, .{ 0xb4, 0x1f, 0x8a, 0x7f, 0x8b, 0xd8, 0x96, 0x0b });
const IDXGIResource = extern struct {
    v: *const extern struct {
        _p: [8]d3d.VOP,
        GetSharedHandle: *const fn (*anyopaque, *?*anyopaque) callconv(.winapi) d3d.HRESULT,
    },
};

/// fill paints the test pattern (BGRA) into buf; alt toggles the bottom strip.
pub fn fill(buf: []u8, w: usize, h: usize, alt: bool) void {
    for (0..h) |y| {
        for (0..w) |x| {
            var c: [3]u8 = undefined; // r g b
            const left = x < w / 2;
            const top = y < h / 2;
            c = if (top and left) .{ 255, 0, 0 } else if (top) .{ 0, 255, 0 } else if (left) .{ 0, 0, 255 } else .{ 255, 255, 255 };
            const dx = if (x > w / 2) x - w / 2 else w / 2 - x;
            if (dx < w / 16 and (if (y > h / 2) y - h / 2 else h / 2 - y) < h / 16) c = .{ 128, 128, 128 };
            if (dx < w / 16 and (if (y > h / 8) y - h / 8 else h / 8 - y) < h / 16) c = .{ 0, 0, 0 };
            if (y >= h - h / 16) c = if (alt) .{ 255, 255, 0 } else .{ 0, 0, 0 };
            const p = buf[(y * w + x) * 4 ..][0..4];
            p.* = .{ c[2], c[1], c[0], 255 };
        }
    }
}

pub fn run(name: []const u8, w: u32, h: u32, fps: u32, seconds: u32, out: *std.Io.Writer) u8 {
    var dev: ?*d3d.ID3D11Device = null;
    var ctx: ?*d3d.ID3D11DeviceContext = null;
    if (d3d.failed(D3D11CreateDevice(null, d3d.D3D_DRIVER_TYPE_HARDWARE, null, d3d.D3D11_CREATE_DEVICE_BGRA_SUPPORT, null, 0, d3d.D3D11_SDK_VERSION, &dev, null, &ctx)) or dev == null) return 10;
    const D = dev.?;
    const C = ctx.?;
    const pix = std.heap.page_allocator.alloc(u8, @as(usize, w) * h * 4) catch return 10;
    var td = d3d.D3D11_TEXTURE2D_DESC{ .Width = w, .Height = h, .MipLevels = 1, .ArraySize = 1, .Format = si.fmt_bgra, .SampleCount = 1, .SampleQuality = 0, .Usage = d3d.USAGE_DEFAULT, .BindFlags = d3d.D3D11_BIND_SHADER_RESOURCE, .CPUAccessFlags = 0, .MiscFlags = 0 };
    const Init = extern struct { p: *const anyopaque, pitch: u32, slice: u32 };
    var frames: [2]?*anyopaque = .{ null, null };
    for (0..2) |i| {
        fill(pix, w, h, i == 1);
        const id = Init{ .p = pix.ptr, .pitch = w * 4, .slice = 0 };
        if (d3d.failed(D.v.CreateTexture2D(@ptrCast(D), &td, &id, &frames[i])) or frames[i] == null) return 10;
    }
    std.heap.page_allocator.free(pix);
    td.BindFlags = d3d.D3D11_BIND_SHADER_RESOURCE | d3d.D3D11_BIND_RENDER_TARGET;
    td.MiscFlags = d3d.MISC_SHARED;
    var tex: ?*anyopaque = null;
    if (d3d.failed(D.v.CreateTexture2D(@ptrCast(D), &td, null, &tex)) or tex == null) return 10;
    var rraw: ?*anyopaque = null;
    if (d3d.failed(d3d.qi(tex.?, &IID_IDXGIResource, &rraw)) or rraw == null) return 10;
    const res: *IDXGIResource = @ptrCast(@alignCast(rraw.?));
    var sh: ?*anyopaque = null;
    _ = res.v.GetSharedHandle(@ptrCast(res), &sh);
    d3d.release(res);
    const share: u32 = @truncate(@intFromPtr(sh orelse return 10));

    var nb: [si.name_len + 40]u8 = undefined;
    const nz = std.fmt.bufPrintZ(&nb, "{s}", .{name}) catch return 2;
    const im = CreateFileMappingA(INVALID, null, PAGE_READWRITE, 0, si.info_size, nz.ptr) orelse return 11;
    const iv = MapViewOfFile(im, FILE_MAP_ALL_ACCESS, 0, 0, 0) orelse return 11;
    var info: [si.info_size]u8 = undefined;
    keeper.encodeInfo(&info, share, w, h, si.fmt_bgra, "rave-mate-ndi --test-sender");
    @memcpy(iv[0..si.info_size], &info);
    var ab: [si.name_len + 40]u8 = undefined;
    const access = CreateMutexA(null, 0, (std.fmt.bufPrintZ(&ab, "{s}_SpoutAccessMutex", .{name}) catch return 2).ptr) orelse return 11;
    const lm = CreateFileMappingA(INVALID, null, PAGE_READWRITE, 0, si.max_senders * si.name_len, "SpoutSenderNames") orelse return 11;
    const lv = MapViewOfFile(lm, FILE_MAP_ALL_ACCESS, 0, 0, 0) orelse return 11;
    const lmx = CreateMutexA(null, 0, "SpoutSenderNames_mutex");
    if (lmx) |m| _ = WaitForSingleObject(m, 67);
    const listed = keeper.nameListInsert(lv[0 .. si.max_senders * si.name_len], name);
    if (lmx) |m| _ = ReleaseMutex(m);
    if (!listed) return 11;
    out.print("{{\"ev\":\"test_sender\",\"name\":\"{s}\",\"w\":{d},\"h\":{d},\"fps\":{d},\"share\":{d}}}\n", .{ name, w, h, fps, share }) catch {};
    out.flush() catch {};

    var t = clock.Ticker.init(fps, 1);
    defer t.deinit();
    const end = clock.nowNs() + @as(u64, seconds) * std.time.ns_per_s;
    var n: u64 = 0;
    var skipped: u64 = 0;
    while (seconds == 0 or clock.nowNs() < end) {
        _ = t.wait();
        const r = WaitForSingleObject(access, 10);
        if (r != 0 and r != 0x80) {
            skipped += 1;
            continue;
        }
        C.v.CopyResource(@ptrCast(C), tex.?, frames[n & 1].?);
        C.v.Flush(@ptrCast(C));
        _ = ReleaseMutex(access);
        n += 1;
    }
    if (lmx) |m| _ = WaitForSingleObject(m, 67);
    _ = keeper.nameListRemove(lv[0 .. si.max_senders * si.name_len], name);
    if (lmx) |m| _ = ReleaseMutex(m);
    out.print("{{\"ev\":\"test_sender_done\",\"frames\":{d},\"skipped\":{d}}}\n", .{ n, skipped }) catch {};
    out.flush() catch {};
    _ = UnmapViewOfFile(iv);
    _ = CloseHandle(im);
    _ = UnmapViewOfFile(lv);
    _ = CloseHandle(lm);
    _ = CloseHandle(access);
    return 0;
}
