//! rave-mate-ndi - republishes Spout senders as NDI(R) sources (same name; NDI prefixes the host).
//! NDI(R) is a registered trademark of Vizrt NDI AB. The runtime is the USER-INSTALLED one (ndi.zig).
//!
//! Modes:
//!   (no args)                      control mode: stdin newline JSON, stdout newline JSON
//!   --send <name>[@fps] ...        standalone: republish the named senders until killed / --seconds
//!   --recv-check <name> [frames]   diagnostic receiver (recvcheck.zig)
//!   --test-sender <name> WxH@fps [seconds] [--event] [--pause A:B]   diagnostic Spout sender (testsender.zig)
//! Control (stdin):  {"op":"set","senders":[{"name":"..","fps":60,"src_fps":30}]}   (declarative full set;
//!                   fps = timer-mode rate, src_fps = route's nominal source fps, 0 = unknown)
//!                   {"op":"quit"}                 EOF = parent gone = exit
//! Events (stdout):  {"ev":"ready","proto":1,"ndi":"<runtime version>","pid":N}
//!                   {"ev":"error","code":"ndi_runtime_missing"|"ndi_symbols"|"ndi_init","msg":".."}
//!                   {"ev":"sender","name":..,"state":"open"|"closed"|"refused"|"source","detail":..}
//!                   {"ev":"stats","name":..,"state":..,"sent":..,"skipped_mutex":..,"skipped_nosender":..,
//!                    "idle":..,"errors":..,"connections":..,"fps":..,"w":..,"h":..,"mode":"event"|"timer",
//!                    "declared_fps":..}   per sender, ~1 s; state starting|waiting|live|idle|stalled|failed
//! Exit codes: 0 ok, 2 usage, 3 NDI runtime not installed, 4 NDI init/symbols failed.
//!
//! Threads: one per sender (frame path: wake -> grab -> async send), main = control, one stats thread.
//! Pacing per sender: EVENT mode when the writer signals "<sender>_RaveMateFrame" (zigenc decode child,
//! d3d.frameEventName): one NDI frame per signal, auto-reset event = newest-wins, no signal for
//! stall_ns = stalled (idle, buffers released, texture kept). Else TIMER mode at the configured fps.
//! Bounded: max_senders slots, 2 staging buffers per sender (spoutsrc.zig), 4 KiB control lines.

const std = @import("std");
const builtin = @import("builtin");
const ndi = @import("ndi.zig");
const clock = @import("clock.zig");
const recvcheck = @import("recvcheck.zig");
const frontend = if (builtin.os.tag == .windows) @import("spoutsrc.zig") else @compileError("rave-mate-ndi: frame source front-end is Windows-only (Spout)");
const d3d = @import("d3d11");
const testsender = if (builtin.os.tag == .windows) @import("testsender.zig") else struct {};

pub const proto: u32 = 1;
pub const max_senders = 8; // = medialink's concurrent route cap
pub const exit_usage: u8 = 2;
pub const exit_runtime_missing: u8 = 3;
pub const exit_init: u8 = 4;
/// conn_poll_ns: how often a sender re-reads its NDI connection count. Zero connections = the frame
/// path idles (no GPU work, no map, no send): an unwatched source costs one timer wake per tick.
const conn_poll_ns: u64 = 250 * std.time.ns_per_ms;
/// stall_ns: event mode without a signal this long = source stalled -> idle until the next signal.
const stall_ns: u64 = std.time.ns_per_s;
/// event_probe_ns: how often timer mode / a stalled sender re-checks the frame event's existence.
const event_probe_ns: u64 = std.time.ns_per_s;
/// settle_ns: event mode waits this long after a signal before reading. The writer signals right
/// after Flush, which only SUBMITS its Blt; a legacy shared texture has no cross-device fence, so an
/// immediate read on our device can still see the previous frame (measured: dup+skip pairs, ~10 % of
/// frames at 720p15 under load). 2 ms covers the writer's GPU Blt; the read stays newest-wins.
const settle_ns: u64 = 2 * std.time.ns_per_ms;
/// remeasure_ns: event mode re-derives the declared rate from the signal clock this often.
const remeasure_ns: u64 = 5 * std.time.ns_per_s;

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

const State = enum(u8) { starting, waiting, live, idle, failed, stalled };
const Mode = enum(u8) { timer, event };

const Slot = struct {
    used: bool = false,
    name: [256]u8 = @splat(0),
    name_len: usize = 0,
    fps: u32 = 60,
    src_fps: std.atomic.Value(u32) = .init(0), // nominal source fps from the route (0 = unknown); updated in place
    mode: std.atomic.Value(u8) = .init(0),
    declared_milli: std.atomic.Value(u32) = .init(0), // NDI frame rate last declared, x1000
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

extern "kernel32" fn OpenEventW(u32, i32, [*:0]const u16) callconv(.winapi) ?*anyopaque;
extern "kernel32" fn WaitForSingleObject(*anyopaque, u32) callconv(.winapi) u32;
extern "kernel32" fn CloseHandle(*anyopaque) callconv(.winapi) i32;
const SYNCHRONIZE: u32 = 0x00100000;

/// openFrameEvent opens the writer's frame event for a sender (null = writer does not signal).
fn openFrameEvent(name: []const u8) ?*anyopaque {
    var b: [d3d.frame_event_max:0]u16 = undefined;
    return OpenEventW(SYNCHRONIZE, 0, d3d.frameEventName(name, &b).ptr);
}

pub const Rate = struct { n: u32, d: u32 };

const std_rates = [_]Rate{
    .{ .n = 24000, .d = 1001 }, .{ .n = 24, .d = 1 },  .{ .n = 25, .d = 1 }, .{ .n = 30000, .d = 1001 },
    .{ .n = 30, .d = 1 },       .{ .n = 48, .d = 1 },  .{ .n = 50, .d = 1 }, .{ .n = 60000, .d = 1001 },
    .{ .n = 60, .d = 1 },       .{ .n = 72, .d = 1 },  .{ .n = 90, .d = 1 }, .{ .n = 100, .d = 1 },
    .{ .n = 120, .d = 1 },      .{ .n = 144, .d = 1 }, .{ .n = 15, .d = 1 }, .{ .n = 10, .d = 1 },
    .{ .n = 20, .d = 1 },       .{ .n = 240, .d = 1 },
};

fn rateF(r: Rate) f64 {
    return @as(f64, @floatFromInt(r.n)) / @as(f64, @floatFromInt(r.d));
}

/// declareRate picks the NDI frame rate for a measured signal rate: the route's nominal fps when
/// known and the measurement agrees within 15 % (an advert that disagrees with the clock is not
/// knowledge - a C920 advertising 30 delivers 15 in low light), else the nearest standard rate
/// within 3 %, else the measurement in 1/1000 steps. measured <= 0 = nominal, else 30.
pub fn declareRate(nominal: u32, measured: f64) Rate {
    if (measured <= 0) return .{ .n = if (nominal > 0) nominal else 30, .d = 1 };
    if (nominal > 0) {
        const nf: f64 = @floatFromInt(nominal);
        if (@abs(measured - nf) <= 0.15 * nf) return .{ .n = nominal, .d = 1 };
    }
    var best: ?Rate = null;
    var best_err: f64 = 0.03; // relative; nearest wins (30 vs 30000/1001 are 0.1 % apart)
    for (std_rates) |r| {
        const e = @abs(measured - rateF(r)) / rateF(r);
        if (e <= best_err) {
            best, best_err = .{ r, e };
        }
    }
    if (best) |r| return r;
    return .{ .n = @intFromFloat(@max(1, @round(measured * 1000))), .d = 1000 };
}

/// RateEst measures the writer's signal rate (event mode). First declaration after >= 1 s and 3
/// signals, then re-derived every remeasure_ns. Before that: nominal, else the mean interval so far.
const RateEst = struct {
    win_start: u64 = 0,
    win_n: u32 = 0,
    done: bool = false,
    have: bool = false, // rate came from a measurement (kept across a stall)
    rate: Rate = .{ .n = 30, .d = 1 },

    fn reset(e: *RateEst, nominal: u32) void {
        e.* = .{ .rate = .{ .n = if (nominal > 0) nominal else 30, .d = 1 } };
    }

    /// resume (after a stall) keeps the last declared rate as the provisional one and re-measures.
    fn @"resume"(e: *RateEst) void {
        e.* = .{ .rate = e.rate, .have = e.have };
    }

    fn signal(e: *RateEst, now: u64, nominal: u32) void {
        if (e.win_n == 0) e.win_start = now;
        e.win_n += 1;
        const span = now -% e.win_start;
        if (e.win_n >= 3 and span >= (if (e.done) remeasure_ns else std.time.ns_per_s)) {
            const m = @as(f64, @floatFromInt(e.win_n - 1)) * 1e9 / @as(f64, @floatFromInt(span));
            e.rate = declareRate(nominal, m);
            e.done = true;
            e.have = true;
            e.win_n = 1;
            e.win_start = now;
        } else if (!e.done and !e.have and nominal == 0 and e.win_n >= 2 and span > 0) {
            e.rate = declareRate(0, @as(f64, @floatFromInt(e.win_n - 1)) * 1e9 / @as(f64, @floatFromInt(span)));
        }
    }
};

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
    var ev: ?*anyopaque = null; // writer's frame event (event mode)
    var probe_at: u64 = 0;
    var last_sig: u64 = 0;
    var stalled = false;
    var opens_seen: u32 = 0;
    var est: RateEst = .{};
    defer if (ev) |h| {
        _ = CloseHandle(h);
    };
    while (!slot.stop.load(.acquire)) {
        var signalled = false;
        if (ev) |h| {
            signalled = WaitForSingleObject(h, @intCast(conn_poll_ns / std.time.ns_per_ms)) == 0;
        } else _ = ticker.wait();
        const now = clock.nowNs();
        // Event existence: probe while in timer mode or stalled, and on every sender reopen.
        if (src.opens != opens_seen or ((ev == null or stalled) and now -% probe_at >= event_probe_ns)) {
            opens_seen = src.opens;
            probe_at = now;
            { // re-open: a held handle would keep a dead writer's object alive
                if (ev) |h| _ = CloseHandle(h);
                ev = openFrameEvent(name);
                if (ev != null and slot.mode.load(.monotonic) != @intFromEnum(Mode.event)) {
                    slot.mode.store(@intFromEnum(Mode.event), .monotonic);
                    est.reset(slot.src_fps.load(.monotonic));
                    last_sig = now;
                    stalled = false;
                    emitLine("{{\"ev\":\"sender\",\"name\":\"{f}\",\"state\":\"mode\",\"detail\":\"event\"}}", .{js(name)});
                } else if (ev == null and slot.mode.load(.monotonic) != @intFromEnum(Mode.timer)) {
                    slot.mode.store(@intFromEnum(Mode.timer), .monotonic);
                    ticker.next_ns = now;
                    stalled = false;
                    emitLine("{{\"ev\":\"sender\",\"name\":\"{f}\",\"state\":\"mode\",\"detail\":\"timer\"}}", .{js(name)});
                }
            }
        }
        if (now -% conn_at >= conn_poll_ns) {
            conn_at = now;
            conns = g_api.send_get_no_connections(snd, 0);
            slot.conns.store(@intCast(@max(0, conns)), .monotonic);
        }
        const event_mode = ev != null;
        if (event_mode) {
            if (signalled) {
                last_sig = now;
                if (stalled) { // resume on the first signal; the stall gap must not enter the rate window
                    stalled = false;
                    est.@"resume"();
                }
                est.signal(now, slot.src_fps.load(.monotonic));
            } else {
                if (!stalled and now -% last_sig >= stall_ns) {
                    stalled = true; // source stopped publishing: idle exactly like 0 connections
                    if (holding) {
                        g_api.send_video_async_v2(snd, null);
                        src.flushed();
                        holding = false;
                    }
                    emitLine("{{\"ev\":\"sender\",\"name\":\"{f}\",\"state\":\"stalled\"}}", .{js(name)});
                }
                if (stalled) slot.state.store(@intFromEnum(State.stalled), .monotonic);
                continue;
            }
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
        if (event_mode) ticker.delay(settle_ns);
        var g = src.acquire(now);
        if (g == .flush_first) {
            g_api.send_video_async_v2(snd, null);
            src.flushed();
            holding = false;
            g = src.acquire(now);
        }
        switch (g) {
            .frame => |f| {
                const r: Rate = if (event_mode) est.rate else .{ .n = slot.fps, .d = 1 };
                slot.declared_milli.store(@intCast(@as(u64, r.n) * 1000 / r.d), .monotonic);
                const vf = ndi.VideoFrameV2{
                    .xres = @intCast(f.w),
                    .yres = @intCast(f.h),
                    .FourCC = ndi.FOURCC_NV12,
                    .frame_rate_N = @intCast(r.n),
                    .frame_rate_D = @intCast(r.d),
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
            const md: Mode = @enumFromInt(s.mode.load(.monotonic));
            const dm: f64 = @floatFromInt(s.declared_milli.load(.monotonic));
            emitLine("{{\"ev\":\"stats\",\"name\":\"{f}\",\"state\":\"{s}\",\"sent\":{d},\"skipped_mutex\":{d},\"skipped_nosender\":{d},\"idle\":{d},\"errors\":{d},\"connections\":{d},\"fps\":{d:.1},\"w\":{d},\"h\":{d},\"mode\":\"{s}\",\"declared_fps\":{d:.3}}}", .{
                js(s.nameSlice()),                @tagName(st),                        sent,
                s.skipped_mutex.load(.monotonic), s.skipped_nosender.load(.monotonic), s.idle.load(.monotonic),
                s.errors.load(.monotonic),        s.conns.load(.monotonic),            fps,
                s.w.load(.monotonic),             s.h.load(.monotonic),                @tagName(md),
                dm / 1000,
            });
        }
    }
}

pub const Want = struct { name: []const u8, fps: u32 = 60, src_fps: u32 = 0 };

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
            if (std.mem.eql(u8, w.name, s.nameSlice()) and clampFps(w.fps) == s.fps) {
                keep = true;
                s.src_fps.store(@min(w.src_fps, 240), .monotonic); // nominal rate: in place, no restart
            }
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
        s.src_fps.store(@min(w.src_fps, 240), .monotonic);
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
                standalone[n_standalone] = parseSpec(v); // args outlive main's body (deinit deferred)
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
            var secs: u32 = 0;
            var opts: testsender.Opts = .{};
            while (args.next()) |o| {
                if (std.mem.eql(u8, o, "--event")) {
                    opts.event = true;
                } else if (std.mem.eql(u8, o, "--pause")) {
                    const v = args.next() orelse return exit_usage;
                    const c = std.mem.indexOfScalar(u8, v, ':') orelse return exit_usage;
                    opts.pause_at = std.fmt.parseInt(u32, v[0..c], 10) catch return exit_usage;
                    opts.pause_for = std.fmt.parseInt(u32, v[c + 1 ..], 10) catch return exit_usage;
                } else secs = std.fmt.parseInt(u32, o, 10) catch return exit_usage;
            }
            return testsender.run(name, w, h, fps, secs, opts, g_out);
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

test "declared rate: nominal when the clock agrees, else snapped measurement" {
    try std.testing.expectEqual(Rate{ .n = 60, .d = 1 }, declareRate(60, 59.4));
    try std.testing.expectEqual(Rate{ .n = 15, .d = 1 }, declareRate(30, 15.02)); // advert lies: clock wins
    try std.testing.expectEqual(Rate{ .n = 30000, .d = 1001 }, declareRate(0, 29.97));
    try std.testing.expectEqual(Rate{ .n = 25, .d = 1 }, declareRate(0, 25.1));
    try std.testing.expectEqual(Rate{ .n = 30, .d = 1 }, declareRate(0, 30.0));
    try std.testing.expectEqual(Rate{ .n = 15, .d = 1 }, declareRate(0, 14.704)); // jittery first interval
    try std.testing.expectEqual(Rate{ .n = 37500, .d = 1000 }, declareRate(0, 37.5));
    try std.testing.expectEqual(Rate{ .n = 50, .d = 1 }, declareRate(50, 0));
    try std.testing.expectEqual(Rate{ .n = 30, .d = 1 }, declareRate(0, 0));
}

test "rate estimator: provisional nominal, measured after 1 s" {
    var e: RateEst = .{};
    e.reset(0);
    const p: u64 = std.time.ns_per_s / 15;
    var t: u64 = 1000;
    e.signal(t, 0);
    t += p;
    e.signal(t, 0);
    try std.testing.expectEqual(Rate{ .n = 15, .d = 1 }, e.rate); // from the mean interval
    for (0..20) |_| {
        t += p;
        e.signal(t, 0);
    }
    try std.testing.expect(e.done);
    try std.testing.expectEqual(Rate{ .n = 15, .d = 1 }, e.rate);
    e.@"resume"();
    t += 20 * std.time.ns_per_s;
    e.signal(t, 0);
    t += std.time.ns_per_s / 60; // one fast interval after a stall: provisional stays the measured 15
    e.signal(t, 0);
    try std.testing.expectEqual(Rate{ .n = 15, .d = 1 }, e.rate);
    e.reset(60);
    try std.testing.expectEqual(Rate{ .n = 60, .d = 1 }, e.rate);
}

test "frame event name is shared with the decode child" {
    var b: [d3d.frame_event_max:0]u16 = undefined;
    try std.testing.expectEqual(@as(usize, "x_RaveMateFrame".len), d3d.frameEventName("x", &b).len);
}

test {
    _ = @import("ndi.zig");
    _ = @import("spoutinfo.zig");
    _ = @import("recvcheck.zig");
    _ = @import("clock.zig");
}
