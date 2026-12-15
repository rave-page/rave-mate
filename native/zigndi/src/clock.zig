//! clock.zig - monotonic ns + fixed-rate ticker, per OS (Windows: QPC + high-resolution waitable
//! timer; Linux: CLOCK_MONOTONIC + absolute clock_nanosleep). No drift: deadlines advance by the
//! exact period in ns; a ticker more than 2 periods late re-anchors instead of bursting.

const std = @import("std");
const builtin = @import("builtin");
const is_windows = builtin.os.tag == .windows;

const win = struct {
    extern "kernel32" fn QueryPerformanceCounter(*i64) callconv(.winapi) i32;
    extern "kernel32" fn QueryPerformanceFrequency(*i64) callconv(.winapi) i32;
    extern "kernel32" fn CreateWaitableTimerExW(?*anyopaque, ?[*:0]const u16, u32, u32) callconv(.winapi) ?*anyopaque;
    extern "kernel32" fn SetWaitableTimer(*anyopaque, *const i64, i32, ?*anyopaque, ?*anyopaque, i32) callconv(.winapi) i32;
    extern "kernel32" fn WaitForSingleObject(*anyopaque, u32) callconv(.winapi) u32;
    extern "kernel32" fn CloseHandle(*anyopaque) callconv(.winapi) i32;
    extern "kernel32" fn Sleep(u32) callconv(.winapi) void;
    const CREATE_WAITABLE_TIMER_HIGH_RESOLUTION: u32 = 0x2;
    const TIMER_ALL_ACCESS: u32 = 0x1F0003;
};

var qpc_freq: i64 = 0;

/// nowNs returns monotonic nanoseconds.
pub fn nowNs() u64 {
    if (is_windows) {
        if (qpc_freq == 0) _ = win.QueryPerformanceFrequency(&qpc_freq);
        var c: i64 = 0;
        _ = win.QueryPerformanceCounter(&c);
        if (qpc_freq <= 0) return 0;
        return @intCast(@divTrunc(@as(i128, c) * std.time.ns_per_s, qpc_freq));
    } else {
        var ts: std.os.linux.timespec = undefined;
        _ = std.os.linux.clock_gettime(.MONOTONIC, &ts);
        return @as(u64, @intCast(ts.sec)) * std.time.ns_per_s + @as(u64, @intCast(ts.nsec));
    }
}

/// sleepNs blocks the calling thread for about ns.
pub fn sleepNs(ns: u64) void {
    if (is_windows) {
        win.Sleep(@intCast(@max(1, ns / std.time.ns_per_ms)));
    } else {
        const ts = std.os.linux.timespec{ .sec = @intCast(ns / std.time.ns_per_s), .nsec = @intCast(ns % std.time.ns_per_s) };
        _ = std.os.linux.clock_nanosleep(.MONOTONIC, .{ .ABSTIME = false }, &ts, null);
    }
}

/// Ticker fires at a fixed rate N/D per second.
pub const Ticker = struct {
    period_ns: u64,
    next_ns: u64,
    timer: ?*anyopaque = null,

    pub fn init(fps_n: u32, fps_d: u32) Ticker {
        const n: u64 = @max(1, fps_n);
        const d: u64 = @max(1, fps_d);
        var t = Ticker{ .period_ns = d * std.time.ns_per_s / n, .next_ns = nowNs() };
        if (is_windows) t.timer = win.CreateWaitableTimerExW(null, null, win.CREATE_WAITABLE_TIMER_HIGH_RESOLUTION, win.TIMER_ALL_ACCESS);
        return t;
    }

    pub fn deinit(t: *Ticker) void {
        if (is_windows) if (t.timer) |h| {
            _ = win.CloseHandle(h);
        };
        t.timer = null;
    }

    /// delay blocks about ns on the ticker's high-resolution timer (sub-ms; plain Sleep is ~1-15 ms).
    pub fn delay(t: *Ticker, ns: u64) void {
        if (is_windows) {
            if (t.timer) |h| {
                const due: i64 = -@as(i64, @intCast(@max(1, ns / 100)));
                if (win.SetWaitableTimer(h, &due, 0, null, null, 0) != 0) {
                    _ = win.WaitForSingleObject(h, 1000);
                    return;
                }
            }
        }
        sleepNs(ns);
    }

    /// wait blocks until the next deadline; returns false when the tick was already overdue
    /// by more than 2 periods (the schedule re-anchors to now).
    pub fn wait(t: *Ticker) bool {
        t.next_ns += t.period_ns;
        const now = nowNs();
        if (now > t.next_ns + 2 * t.period_ns) {
            t.next_ns = now;
            return false;
        }
        if (now >= t.next_ns) return true;
        const left = t.next_ns - now;
        if (is_windows) {
            if (t.timer) |h| {
                const due: i64 = -@as(i64, @intCast(left / 100)); // relative, 100 ns units
                if (win.SetWaitableTimer(h, &due, 0, null, null, 0) != 0) {
                    _ = win.WaitForSingleObject(h, 1000);
                    return true;
                }
            }
            win.Sleep(@intCast(@max(1, left / std.time.ns_per_ms)));
        } else {
            const ts = std.os.linux.timespec{ .sec = @intCast(t.next_ns / std.time.ns_per_s), .nsec = @intCast(t.next_ns % std.time.ns_per_s) };
            _ = std.os.linux.clock_nanosleep(.MONOTONIC, .{ .ABSTIME = true }, &ts, null);
        }
        return true;
    }
};

test "ticker period from N/D" {
    var t = Ticker.init(60000, 1001);
    defer t.deinit();
    try std.testing.expectEqual(@as(u64, 16_683_333), t.period_ns);
}
