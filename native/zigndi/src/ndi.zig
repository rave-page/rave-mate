//! ndi.zig - hand-declared NDI C ABI subset, resolved at runtime from the USER-INSTALLED runtime.
//!
//! Nothing from the NDI SDK is vendored (public repo). Layouts below were checked against the SDK
//! docs (docs.ndi.video: send / recv / find / frame types) and pinned by the comptime asserts at the
//! bottom; enums are C `int`, `bool` is 1 byte, MS x64 alignment.
//!
//! Runtime: dir from env NDI_RUNTIME_DIR_V6 (fallback V5), file Processing.NDI.Lib.x64.dll.
//! NDI(R) is a registered trademark of Vizrt NDI AB.

const std = @import("std");

extern "kernel32" fn LoadLibraryW([*:0]const u16) callconv(.winapi) ?*anyopaque;
extern "kernel32" fn GetProcAddress(*anyopaque, [*:0]const u8) callconv(.winapi) ?*const anyopaque;
extern "kernel32" fn GetEnvironmentVariableW([*:0]const u16, ?[*]u16, u32) callconv(.winapi) u32;

pub const dll_name = "Processing.NDI.Lib.x64.dll";

pub fn fourcc(a: u8, b: u8, c: u8, d: u8) u32 {
    return @as(u32, a) | (@as(u32, b) << 8) | (@as(u32, c) << 16) | (@as(u32, d) << 24);
}
pub const FOURCC_NV12 = fourcc('N', 'V', '1', '2');
pub const FOURCC_BGRA = fourcc('B', 'G', 'R', 'A');
pub const FOURCC_BGRX = fourcc('B', 'G', 'R', 'X');
pub const FOURCC_UYVY = fourcc('U', 'Y', 'V', 'Y');

pub const frame_format_progressive: c_int = 1;
pub const timecode_synthesize: i64 = std.math.maxInt(i64);

pub const frame_type_none: c_int = 0;
pub const frame_type_video: c_int = 1;
pub const frame_type_error: c_int = 4;

pub const recv_color_BGRX_BGRA: c_int = 0;
pub const recv_bandwidth_highest: c_int = 100;

pub const SendCreate = extern struct {
    p_ndi_name: ?[*:0]const u8,
    p_groups: ?[*:0]const u8 = null,
    clock_video: bool,
    clock_audio: bool,
};

pub const Source = extern struct {
    p_ndi_name: ?[*:0]const u8 = null,
    p_url_address: ?[*:0]const u8 = null, // union with deprecated p_ip_address
};

/// NDIlib_video_frame_v2_t. line_stride_in_bytes shares a union with data_size_in_bytes (int).
pub const VideoFrameV2 = extern struct {
    xres: c_int = 0,
    yres: c_int = 0,
    FourCC: u32 = 0,
    frame_rate_N: c_int = 0,
    frame_rate_D: c_int = 0,
    picture_aspect_ratio: f32 = 0,
    frame_format_type: c_int = frame_format_progressive,
    timecode: i64 = timecode_synthesize,
    p_data: ?[*]const u8 = null,
    line_stride_in_bytes: c_int = 0,
    p_metadata: ?[*:0]const u8 = null,
    timestamp: i64 = 0,
};

pub const FindCreate = extern struct {
    show_local_sources: bool = true,
    p_groups: ?[*:0]const u8 = null,
    p_extra_ips: ?[*:0]const u8 = null,
};

pub const RecvCreateV3 = extern struct {
    source_to_connect_to: Source,
    color_format: c_int = recv_color_BGRX_BGRA,
    bandwidth: c_int = recv_bandwidth_highest,
    allow_video_fields: bool = false,
    p_ndi_recv_name: ?[*:0]const u8 = null,
};

comptime {
    std.debug.assert(@sizeOf(SendCreate) == 24);
    std.debug.assert(@offsetOf(SendCreate, "clock_video") == 16 and @offsetOf(SendCreate, "clock_audio") == 17);
    std.debug.assert(@sizeOf(Source) == 16);
    std.debug.assert(@sizeOf(VideoFrameV2) == 72);
    std.debug.assert(@offsetOf(VideoFrameV2, "FourCC") == 8);
    std.debug.assert(@offsetOf(VideoFrameV2, "picture_aspect_ratio") == 20);
    std.debug.assert(@offsetOf(VideoFrameV2, "frame_format_type") == 24);
    std.debug.assert(@offsetOf(VideoFrameV2, "timecode") == 32);
    std.debug.assert(@offsetOf(VideoFrameV2, "p_data") == 40);
    std.debug.assert(@offsetOf(VideoFrameV2, "line_stride_in_bytes") == 48);
    std.debug.assert(@offsetOf(VideoFrameV2, "p_metadata") == 56);
    std.debug.assert(@offsetOf(VideoFrameV2, "timestamp") == 64);
    std.debug.assert(@sizeOf(FindCreate) == 24);
    std.debug.assert(@sizeOf(RecvCreateV3) == 40);
    std.debug.assert(@offsetOf(RecvCreateV3, "color_format") == 16);
    std.debug.assert(@offsetOf(RecvCreateV3, "bandwidth") == 20);
    std.debug.assert(@offsetOf(RecvCreateV3, "allow_video_fields") == 24);
    std.debug.assert(@offsetOf(RecvCreateV3, "p_ndi_recv_name") == 32);
}

pub const Api = struct {
    initialize: *const fn () callconv(.c) bool,
    destroy: *const fn () callconv(.c) void,
    version: *const fn () callconv(.c) [*:0]const u8,
    send_create: *const fn (*const SendCreate) callconv(.c) ?*anyopaque,
    send_destroy: *const fn (*anyopaque) callconv(.c) void,
    send_video_v2: *const fn (*anyopaque, ?*const VideoFrameV2) callconv(.c) void,
    send_video_async_v2: *const fn (*anyopaque, ?*const VideoFrameV2) callconv(.c) void,
    send_get_no_connections: *const fn (*anyopaque, u32) callconv(.c) c_int,
    find_create_v2: *const fn (*const FindCreate) callconv(.c) ?*anyopaque,
    find_destroy: *const fn (*anyopaque) callconv(.c) void,
    find_get_current_sources: *const fn (*anyopaque, *u32) callconv(.c) ?[*]const Source,
    find_wait_for_sources: *const fn (*anyopaque, u32) callconv(.c) bool,
    recv_create_v3: *const fn (*const RecvCreateV3) callconv(.c) ?*anyopaque,
    recv_destroy: *const fn (*anyopaque) callconv(.c) void,
    recv_capture_v2: *const fn (*anyopaque, ?*VideoFrameV2, ?*anyopaque, ?*anyopaque, u32) callconv(.c) c_int,
    recv_free_video_v2: *const fn (*anyopaque, *const VideoFrameV2) callconv(.c) void,
};

pub const LoadError = error{ RuntimeMissing, SymbolMissing };

/// runtimePath writes "<dir>\Processing.NDI.Lib.x64.dll" (UTF-16, 0-terminated) for the first set env
/// var of NDI_RUNTIME_DIR_V6 / _V5. null = neither set.
pub fn runtimePath(buf: []u16) ?[:0]const u16 {
    const vars = [_][:0]const u16{
        std.unicode.utf8ToUtf16LeStringLiteral("NDI_RUNTIME_DIR_V6"),
        std.unicode.utf8ToUtf16LeStringLiteral("NDI_RUNTIME_DIR_V5"),
    };
    const file = std.unicode.utf8ToUtf16LeStringLiteral("\\" ++ dll_name);
    for (vars) |v| {
        const n = GetEnvironmentVariableW(v.ptr, buf.ptr, @intCast(buf.len));
        if (n == 0 or n + file.len + 1 > buf.len) continue;
        var end: usize = n;
        if (buf[end - 1] == '\\' or buf[end - 1] == '/') end -= 1;
        @memcpy(buf[end..][0..file.len], file);
        buf[end + file.len] = 0;
        return buf[0 .. end + file.len :0];
    }
    return null;
}

/// load resolves the runtime + every symbol this exe uses. Never falls back to a bare-name search
/// (DLL planting): the absolute path from the installer's env var or nothing.
pub fn load() LoadError!Api {
    var pb: [1024]u16 = undefined;
    const p = runtimePath(&pb) orelse return error.RuntimeMissing;
    const h = LoadLibraryW(p.ptr) orelse return error.RuntimeMissing;
    var api: Api = undefined;
    inline for (.{
        .{ "initialize", "NDIlib_initialize" },
        .{ "destroy", "NDIlib_destroy" },
        .{ "version", "NDIlib_version" },
        .{ "send_create", "NDIlib_send_create" },
        .{ "send_destroy", "NDIlib_send_destroy" },
        .{ "send_video_v2", "NDIlib_send_send_video_v2" },
        .{ "send_video_async_v2", "NDIlib_send_send_video_async_v2" },
        .{ "send_get_no_connections", "NDIlib_send_get_no_connections" },
        .{ "find_create_v2", "NDIlib_find_create_v2" },
        .{ "find_destroy", "NDIlib_find_destroy" },
        .{ "find_get_current_sources", "NDIlib_find_get_current_sources" },
        .{ "find_wait_for_sources", "NDIlib_find_wait_for_sources" },
        .{ "recv_create_v3", "NDIlib_recv_create_v3" },
        .{ "recv_destroy", "NDIlib_recv_destroy" },
        .{ "recv_capture_v2", "NDIlib_recv_capture_v2" },
        .{ "recv_free_video_v2", "NDIlib_recv_free_video_v2" },
    }) |e| {
        const sym = GetProcAddress(h, e[1]) orelse return error.SymbolMissing;
        @field(api, e[0]) = @ptrCast(@alignCast(sym));
    }
    return api;
}

test "struct layouts match the documented NDI ABI" {
    // comptime block above is the real gate; this keeps it referenced by `zig build test`.
    try std.testing.expectEqual(@as(usize, 72), @sizeOf(VideoFrameV2));
    try std.testing.expectEqual(@as(u32, 0x3231564E), FOURCC_NV12); // 'N','V','1','2' little-endian
    try std.testing.expectEqual(@as(usize, 40), @sizeOf(RecvCreateV3));
}
