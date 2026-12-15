//! rave-mate-ndi - republishes Spout senders as NDI(R) sources (same name; NDI prefixes the host).
//! NDI(R) is a registered trademark of Vizrt NDI AB. The runtime is the USER-INSTALLED one (ndi.zig).
//!
//! Modes:
//!   (no args)                      control mode: stdin newline JSON, stdout newline JSON
//!   --send <name>[@fps] ...        standalone: republish the named senders until killed / --seconds
//!   --recv-check <name> [frames]   diagnostic receiver (recvcheck.zig)
//!   --test-sender <name> WxH@fps [seconds]   diagnostic Spout sender (testsender.zig)
//! Control (stdin):  {"op":"set","senders":[{"name":"..","fps":60}]}   (declarative full set)
//!                   {"op":"quit"}                 EOF = parent gone = exit
//! Events (stdout):  {"ev":"ready","proto":1,"ndi":"<runtime version>","pid":N}
//!                   {"ev":"error","code":"ndi_runtime_missing"|"ndi_symbols"|"ndi_init","msg":".."}
//!                   {"ev":"sender","name":..,"state":"open"|"closed"|"refused"|"source","detail":..}
//!                   {"ev":"stats","name":..,"state":..,"sent":..,"skipped_mutex":..,"skipped_nosender":..,
//!                    "idle":..,"errors":..,"connections":..,"fps":..,"w":..,"h":..}   per sender, ~1 s
//! Exit codes: 0 ok, 2 usage, 3 NDI runtime not installed, 4 NDI init/symbols failed.
//!
//! Threads: one per sender (frame path: tick -> grab -> async send), main = control, one stats thread.
//! Bounded: max_senders slots, 2 staging buffers per sender (spoutsrc.zig), 4 KiB control lines.

const std = @import("std");
const builtin = @import("builtin");
const ndi = @import("ndi.zig");
const clock = @import("clock.zig");
const recvcheck = @import("recvcheck.zig");
const frontend = if (builtin.os.tag == .windows) @import("spoutsrc.zig") else @compileError("rave-mate-ndi: frame source front-end is Windows-only (Spout)");
const testsender = if (builtin.os.tag == .windows) @import("testsender.zig") else struct {};

pub const proto: u32 = 1;
pub const max_senders = 8; // = medialink's concurrent route cap
pub const exit_usage: u8 = 2;
pub const exit_runtime_missing: u8 = 3;
pub const exit_init: u8 = 4;
/// conn_poll_ns: how often a sender re-reads its NDI connection count. Zero connections = the frame
/// path idles (no GPU work, no map, no send): an unwatched source costs one timer wake per tick.
const conn_poll_ns: u64 = 250 * std.time.ns_per_ms;

// ── output (one writer, serialised) ──

const SpinLock = struct {
    v: std.atomic.Value(u32) = .init(0),
    fn lock(l: *SpinLock) void {
        while (l.v.cmpxchgWeak(0, 1, .acquire, .monotonic) != null) std.Thread.yield() catch {};
    }
    fn unlock(l: *SpinLock) void {
        l.v.store(0, .release);
    }
};

var out_mu: SpinLock = .{};
var g_out: *std.Io.Writer = undefined;

fn emitLine(comptime fmt: []const u8, args: anytype) void {
    out_mu.lock();
    defer out_mu.unlock();
    g_out.print(fmt ++ "\n", args) catch return;
    g_out.flush() catch return;
}

/// JsonStr formats a string as JSON string contents (quotes/backslashes/control bytes escaped).
pub const JsonStr = struct {
    s: []const u8,
    pub fn format(self: JsonStr, w: *std.Io.Writer) std.Io.Writer.Error!void {
        for (self.s) |c| switch (c) {
            '"' => try w.writeAll("\\\""),
            '\\' => try w.writeAll("\\\\"),
            0...0x1f => try w.print("\\u{x:0>4}", .{c}),
            else => try w.writeByte(c),
        };
    }
};

fn js(s: []const u8) JsonStr {
    return .{ .s = s };
}

// ── sender slots ──

const State = enum(u8) { starting, waiting, live, idle, failed };

const Slot = struct {
    used: bool = false,
    name: [256]u8 = @splat(0),
    name_len: usize = 0,
    fps: u32 = 60,
    thread: ?std.Thread = null,
    stop: std.atomic.Value(bool) = .init(false),
    state: std.atomic.Value(u8) = .init(0),
    sent: std.atomic.Value(u64) = .init(0),
    skipped_mutex: std.atomic.Value(u64) = .init(0),
    skipped_nosender: std.atomic.Value(u64) = .init(0),
    idle: std.atomic.Value(u64) = .init(0),
    errors: std.atomic.Value(u64) = .init(0),
    conns: std.atomic.Value(u32) = .init(0),
    w: std.atomic.Value(u32) = .init(0),
    h: std.atomic.Value(u32) = .init(0),
    last_sent: u64 = 0, // stats-thread only
    last_ns: u64 = 0,

    fn nameSlice(s: *const Slot) []const u8 {
        return s.name[0..s.name_len];
    }
};

var slots: [max_senders]Slot = @splat(.{});
var slots_mu: SpinLock = .{};
var g_api: ndi.Api = undefined;

fn senderMain(slot: *Slot) void {
    const name = slot.nameSlice();
    var nz: [257]u8 = @splat(0);
    @memcpy(nz[0..name.len], name);
    const sc = ndi.SendCreate{ .p_ndi_name = @ptrCast(&nz), .clock_video = false, .clock_audio = false };
    const snd = g_api.send_create(&sc) orelse {
        slot.state.store(@intFromEnum(State.failed), .monotonic);
        emitLine("{{\"ev\":\"sender\",\"name\":\"{f}\",\"state\":\"refused\",\"detail\":\"NDIlib_send_create failed\"}}", .{js(name)});
        return;
    };
    emitLine("{{\"ev\":\"sender\",\"name\":\"{f}\",\"state\":\"open\",\"fps\":{d}}}", .{ js(name), slot.fps });
    var src = frontend.Source.init(name, slot.fps);
    var ticker = clock.Ticker.init(slot.fps, 1);
    var conn_at: u64 = 0;
    var conns: c_int = 0;
    var holding = false; // NDI owns one of our buffers (async send in flight)
    var last_err: []const u8 = "";
    var was_open = false;
    while (!slot.stop.load(.acquire)) {
        _ = ticker.wait();
        const now = clock.nowNs();
        if (now -% conn_at >= conn_poll_ns) {
            conn_at = now;
            conns = g_api.send_get_no_connections(snd, 0);
            slot.conns.store(@intCast(@max(0, conns)), .monotonic);
        }
        if (conns <= 0) {
            if (holding) { // last receiver left: hand nothing to NDI, release our buffers
                g_api.send_video_async_v2(snd, null);
                src.flushed();
                holding = false;
            }
            _ = slot.idle.fetchAdd(1, .monotonic);
            slot.state.store(@intFromEnum(State.idle), .monotonic);
            continue;
        }
        var g = src.acquire(now);
        if (g == .flush_first) {
            g_api.send_video_async_v2(snd, null);
            src.flushed();
            holding = false;
            g = src.acquire(now);
        }
        switch (g) {
            .frame => |f| {
                const vf = ndi.VideoFrameV2{
                    .xres = @intCast(f.w),
                    .yres = @intCast(f.h),
                    .FourCC = ndi.FOURCC_NV12,
                    .frame_rate_N = @intCast(slot.fps),
                    .frame_rate_D = 1,
                    .picture_aspect_ratio = 0, // 0 = square pixels (w/h)
                    .p_data = f.data,
                    .line_stride_in_bytes = @intCast(f.stride),
                    .p_metadata = frontend.color_meta.ptr,
                };
                g_api.send_video_async_v2(snd, &vf);
                src.afterSend();
                holding = true;
                _ = slot.sent.fetchAdd(1, .monotonic);
                slot.w.store(f.w, .monotonic);
                slot.h.store(f.h, .monotonic);
                slot.state.store(@intFromEnum(State.live), .monotonic);
                if (!was_open) {
                    was_open = true;
                    emitLine("{{\"ev\":\"sender\",\"name\":\"{f}\",\"state\":\"source\",\"detail\":\"{d}x{d} on {f}\"}}", .{ js(name), f.w, f.h, js(src.adapterName()) });
                }
            },
            .nosender => {
                was_open = false;
                _ = slot.skipped_nosender.fetchAdd(1, .monotonic);
                slot.state.store(@intFromEnum(State.waiting), .monotonic);
            },
            .mutex_timeout => _ = slot.skipped_mutex.fetchAdd(1, .monotonic),
            .flush_first => _ = slot.errors.fetchAdd(1, .monotonic), // second teardown in one tick: next tick
            .err => |e| {
                _ = slot.errors.fetchAdd(1, .monotonic);
                slot.state.store(@intFromEnum(State.failed), .monotonic);
                if (!std.mem.eql(u8, e, last_err)) {
                    last_err = e;
                    emitLine("{{\"ev\":\"sender\",\"name\":\"{f}\",\"state\":\"source\",\"detail\":\"error {s}\"}}", .{ js(name), e });
                }
            },
        }
    }
    g_api.send_video_async_v2(snd, null); // synchronise: NDI releases every buffer before we free them
    src.deinit();
    ticker.deinit();
    g_api.send_destroy(snd);
    emitLine("{{\"ev\":\"sender\",\"name\":\"{f}\",\"state\":\"closed\"}}", .{js(name)});
}

fn statsMain() void {
    while (true) {
        clock.sleepNs(std.time.ns_per_s);
        slots_mu.lock();
        defer slots_mu.unlock();
        const now = clock.nowNs();
        for (&slots) |*s| {
            if (!s.used) continue;
            const sent = s.sent.load(.monotonic);
            const dt = now -% s.last_ns;
            const fps: f64 = if (s.last_ns != 0 and dt > 0) @as(f64, @floatFromInt(sent - s.last_sent)) * 1e9 / @as(f64, @floatFromInt(dt)) else 0;
            s.last_sent, s.last_ns = .{ sent, now };
            const st: State = @enumFromInt(s.state.load(.monotonic));
            emitLine("{{\"ev\":\"stats\",\"name\":\"{f}\",\"state\":\"{s}\",\"sent\":{d},\"skipped_mutex\":{d},\"skipped_nosender\":{d},\"idle\":{d},\"errors\":{d},\"connections\":{d},\"fps\":{d:.1},\"w\":{d},\"h\":{d}}}", .{
                js(s.nameSlice()),                @tagName(st),                        sent,
                s.skipped_mutex.load(.monotonic), s.skipped_nosender.load(.monotonic), s.idle.load(.monotonic),
                s.errors.load(.monotonic),        s.conns.load(.monotonic),            fps,
                s.w.load(.monotonic),             s.h.load(.monotonic),
            });
        }
    }
}

pub const Want = struct { name: []const u8, fps: u32 = 60 };

/// clampFps keeps the configured rate in 1..240 (0 = default 60).
pub fn clampFps(f: u32) u32 {
    return if (f == 0) 60 else @min(f, 240);
}

/// reconcile makes the running sender set equal to want (stop removed/changed, start new). Bounded:
/// senders beyond max_senders are refused with an event.
fn reconcile(want: []const Want) void {
    var stopping: [max_senders]?*Slot = @splat(null);
    slots_mu.lock();
    for (&slots, 0..) |*s, i| {
        if (!s.used) continue;
        var keep = false;
        for (want) |w| {
            if (std.mem.eql(u8, w.name, s.nameSlice()) and clampFps(w.fps) == s.fps) keep = true;
        }
        if (!keep) {
            s.stop.store(true, .release);
            stopping[i] = s;
        }
    }
    slots_mu.unlock();
    for (stopping) |o| if (o) |s| {
        if (s.thread) |t| t.join();
        slots_mu.lock();
        s.* = .{};
        slots_mu.unlock();
    };
    for (want, 0..) |w, wi| {
        if (w.name.len == 0 or w.name.len >= 256) continue;
        var dup = false;
        for (want[0..wi]) |p| if (std.mem.eql(u8, p.name, w.name)) {
            dup = true;
        };
        if (dup) continue;
        slots_mu.lock();
        var running = false;
        var free: ?*Slot = null;
        for (&slots) |*s| {
            if (s.used and std.mem.eql(u8, s.nameSlice(), w.name)) running = true;
            if (!s.used and free == null) free = s;
        }
        if (running) {
            slots_mu.unlock();
            continue;
        }
        const s = free orelse {
            slots_mu.unlock();
            emitLine("{{\"ev\":\"sender\",\"name\":\"{f}\",\"state\":\"refused\",\"detail\":\"cap {d} senders\"}}", .{ js(w.name), max_senders });
            continue;
        };
        s.* = .{ .used = true, .fps = clampFps(w.fps) };
        @memcpy(s.name[0..w.name.len], w.name);
        s.name_len = w.name.len;
        slots_mu.unlock();
        s.thread = std.Thread.spawn(.{}, senderMain, .{s}) catch {
            slots_mu.lock();
            s.* = .{};
            slots_mu.unlock();
            continue;
        };
    }
}

const Cmd = struct {
    op: []const u8 = "",
    senders: []const Want = &.{},
};

/// parseCmd decodes one control line (unknown fields ignored). null = malformed.
pub fn parseCmd(arena: std.mem.Allocator, line: []const u8) ?Cmd {
    return std.json.parseFromSliceLeaky(Cmd, arena, line, .{ .ignore_unknown_fields = true }) catch null;
}

/// parseSpec splits "name@fps" (fps optional). Names may contain '@': only a trailing all-digit
/// suffix counts as the rate.
pub fn parseSpec(s: []const u8) Want {
    if (std.mem.lastIndexOfScalar(u8, s, '@')) |at| {
        if (std.fmt.parseInt(u32, s[at + 1 ..], 10)) |f| return .{ .name = s[0..at], .fps = f } else |_| {}
    }
    return .{ .name = s };
}

fn loadNdi() u8 {
    g_api = ndi.load() catch |e| {
        if (e == error.RuntimeMissing) {
            emitLine("{{\"ev\":\"error\",\"code\":\"ndi_runtime_missing\",\"msg\":\"NDI runtime not installed (NDI_RUNTIME_DIR_V6/V5 unset or {s} missing)\"}}", .{ndi.dll_name});
            return exit_runtime_missing;
        }
        emitLine("{{\"ev\":\"error\",\"code\":\"ndi_symbols\",\"msg\":\"NDI runtime lacks a required export\"}}", .{});
        return exit_init;
    };
    if (!g_api.initialize()) {
        emitLine("{{\"ev\":\"error\",\"code\":\"ndi_init\",\"msg\":\"NDIlib_initialize failed (unsupported CPU?)\"}}", .{});
        return exit_init;
    }
    return 0;
}

pub fn main(init: std.process.Init) !u8 {
    const gpa = init.gpa;
    var out_buf: [8 * 1024]u8 = undefined;
    var stdout_writer = std.Io.File.stdout().writerStreaming(init.io, &out_buf);
    g_out = &stdout_writer.interface;

    var args = try std.process.Args.Iterator.initAllocator(init.minimal.args, gpa);
    defer args.deinit();
    _ = args.next();
    var standalone: [max_senders]Want = undefined;
    var n_standalone: usize = 0;
    var seconds: u64 = 0;
    while (args.next()) |a| {
        if (std.mem.eql(u8, a, "--send")) {
            const v = args.next() orelse return exit_usage;
            if (n_standalone < max_senders) {
                standalone[n_standalone] = parseSpec(try gpa.dupe(u8, v));
                n_standalone += 1;
            }
        } else if (std.mem.eql(u8, a, "--seconds")) {
            seconds = std.fmt.parseInt(u64, args.next() orelse return exit_usage, 10) catch return exit_usage;
        } else if (std.mem.eql(u8, a, "--recv-check")) {
            const name = args.next() orelse return exit_usage;
            const frames = if (args.next()) |f| std.fmt.parseInt(u32, f, 10) catch 120 else 120;
            if (loadNdi() != 0) return exit_runtime_missing;
            return recvcheck.run(g_api, name, frames, g_out);
        } else if (std.mem.eql(u8, a, "--test-sender")) {
            const name = args.next() orelse return exit_usage;
            const spec = args.next() orelse return exit_usage;
            var w: u32 = 0;
            var h: u32 = 0;
            var fps: u32 = 0;
            var it = std.mem.tokenizeAny(u8, spec, "x@");
            w = std.fmt.parseInt(u32, it.next() orelse return exit_usage, 10) catch return exit_usage;
            h = std.fmt.parseInt(u32, it.next() orelse return exit_usage, 10) catch return exit_usage;
            fps = std.fmt.parseInt(u32, it.next() orelse return exit_usage, 10) catch return exit_usage;
            const secs = if (args.next()) |s| std.fmt.parseInt(u32, s, 10) catch 0 else 0;
            return testsender.run(name, w, h, fps, secs, g_out);
        } else return exit_usage;
    }

    const rc = loadNdi();
    if (rc != 0) return rc;
    emitLine("{{\"ev\":\"ready\",\"proto\":{d},\"ndi\":\"{f}\",\"pid\":{d}}}", .{ proto, js(std.mem.span(g_api.version())), currentPid() });
    const st = try std.Thread.spawn(.{}, statsMain, .{});
    st.detach();

    if (n_standalone > 0) {
        reconcile(standalone[0..n_standalone]);
        const end = clock.nowNs() + seconds * std.time.ns_per_s;
        while (seconds == 0 or clock.nowNs() < end) clock.sleepNs(200 * std.time.ns_per_ms);
        reconcile(&.{});
        return 0;
    }

    var in_buf: [4 * 1024]u8 = undefined;
    var stdin_reader = std.Io.File.stdin().readerStreaming(init.io, &in_buf);
    const in = &stdin_reader.interface;
    var arena_state: std.heap.ArenaAllocator = .init(gpa);
    defer arena_state.deinit();
    while (true) {
        const line = in.takeDelimiter('\n') catch |err| switch (err) {
            error.StreamTooLong => { // over-long line: drop it (bounded buffer)
                _ = in.discardDelimiterInclusive('\n') catch break;
                continue;
            },
            error.ReadFailed => break,
        } orelse break; // EOF: parent gone
        _ = arena_state.reset(.retain_capacity);
        const cmd = parseCmd(arena_state.allocator(), std.mem.trim(u8, line, " \r\t")) orelse continue;
        if (std.mem.eql(u8, cmd.op, "set")) {
            reconcile(cmd.senders);
        } else if (std.mem.eql(u8, cmd.op, "quit")) break;
    }
    reconcile(&.{});
    return 0;
}

extern "kernel32" fn GetCurrentProcessId() callconv(.winapi) u32;
fn currentPid() u32 {
    return GetCurrentProcessId();
}

test "control line parsing" {
    var a = std.heap.ArenaAllocator.init(std.testing.allocator);
    defer a.deinit();
    const c = parseCmd(a.allocator(), "{\"op\":\"set\",\"senders\":[{\"name\":\"rave-mate link A\",\"fps\":30},{\"name\":\"B\"}],\"x\":1}").?;
    try std.testing.expectEqualStrings("set", c.op);
    try std.testing.expectEqual(@as(usize, 2), c.senders.len);
    try std.testing.expectEqual(@as(u32, 30), c.senders[0].fps);
    try std.testing.expectEqual(@as(u32, 60), c.senders[1].fps);
    try std.testing.expect(parseCmd(a.allocator(), "nope") == null);
}

test "spec + fps clamp + json escape" {
    const w = parseSpec("rave-mate link Spout2PW (VRChat): VRCSender1@60");
    try std.testing.expectEqualStrings("rave-mate link Spout2PW (VRChat): VRCSender1", w.name);
    try std.testing.expectEqual(@as(u32, 60), w.fps);
    try std.testing.expectEqualStrings("a@b", parseSpec("a@b").name);
    try std.testing.expectEqual(@as(u32, 60), clampFps(0));
    try std.testing.expectEqual(@as(u32, 240), clampFps(1000));
    var buf: [64]u8 = undefined;
    const s = try std.fmt.bufPrint(&buf, "{f}", .{js("a\"b\\c\n")});
    try std.testing.expectEqualStrings("a\\\"b\\\\c\\u000a", s);
}

test {
    _ = @import("ndi.zig");
    _ = @import("spoutinfo.zig");
    _ = @import("recvcheck.zig");
    _ = @import("clock.zig");
}
