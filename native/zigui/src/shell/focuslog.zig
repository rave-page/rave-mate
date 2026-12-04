//! Focus-gain evidence (2026-12-03 focus steal, .devnotes/FOCUS_STEAL_2026-12-04.md): one log line
//! per transition of the rave-mate window to ACTIVE / keyboard focus, saying who lost it, what the
//! shell last did, and whether a user input preceded it. Pure parts here (tested); the Win32
//! lookups live in winshell.zig. Window thread only, rare events: off every realtime path.

const std = @import("std");

/// user_window_ms: an input within this window before activation counts as its cause.
pub const user_window_ms: i64 = 200;
/// min_gap_ms: at most one line per second; the rest are counted and reported on the next line.
pub const min_gap_ms: i64 = 1000;

pub const Limiter = struct {
    last_ms: i64 = std.math.minInt(i64) / 2,
    suppressed: u32 = 0,

    /// admit returns the suppressed count to report when a line may go out now, else null.
    pub fn admit(l: *Limiter, now_ms: i64) ?u32 {
        if (now_ms - l.last_ms < min_gap_ms) {
            l.suppressed +|= 1;
            return null;
        }
        const s = l.suppressed;
        l.suppressed = 0;
        l.last_ms = now_ms;
        return s;
    }
};

pub const Cause = enum { user_click, user_input, no_user_input };

/// classify: input on OUR window (mouse/key/WM_MOUSEACTIVATE) beats any system-wide input; neither
/// within user_window_ms = something activated us programmatically. Ages < 0 = never seen.
pub fn classify(our_input_age_ms: i64, sys_input_age_ms: i64) Cause {
    if (our_input_age_ms >= 0 and our_input_age_ms <= user_window_ms) return .user_click;
    if (sys_input_age_ms >= 0 and sys_input_age_ms <= user_window_ms) return .user_input;
    return .no_user_input;
}

pub const Event = struct {
    kind: []const u8, // "activate" | "setfocus"
    other_hwnd: usize, // window that lost activation/focus (0 = unknown)
    other_pid: u32,
    other_exe: []const u8, // basename, "" = unknown
    last_ui: []const u8, // last UiMsg tag handled ("" = none)
    last_ui_age_ms: i64, // < 0 = none
    our_input_age_ms: i64,
    sys_input_age_ms: i64,
    suppressed: u32,
};

/// format renders one log line into buf (truncates on overflow).
pub fn format(buf: []u8, e: Event) []const u8 {
    const cause = classify(e.our_input_age_ms, e.sys_input_age_ms);
    return std.fmt.bufPrint(buf, "focus: rave-mate window {s} ({s}) from hwnd=0x{x} pid={d} exe={s} lastUi={s}@{d}ms ourInput={d}ms sysInput={d}ms suppressed={d}", .{
        e.kind,
        @tagName(cause),
        e.other_hwnd,
        e.other_pid,
        if (e.other_exe.len == 0) "?" else e.other_exe,
        if (e.last_ui.len == 0) "-" else e.last_ui,
        e.last_ui_age_ms,
        e.our_input_age_ms,
        e.sys_input_age_ms,
        e.suppressed,
    }) catch buf;
}

/// baseName returns the file name of a Windows path (UTF-8).
pub fn baseName(p: []const u8) []const u8 {
    const i = std.mem.lastIndexOfAny(u8, p, "\\/") orelse return p;
    return p[i + 1 ..];
}

test "limiter: one line per second, counts the rest" {
    var l: Limiter = .{};
    try std.testing.expectEqual(@as(?u32, 0), l.admit(10_000));
    try std.testing.expectEqual(@as(?u32, null), l.admit(10_100));
    try std.testing.expectEqual(@as(?u32, null), l.admit(10_900));
    try std.testing.expectEqual(@as(?u32, 2), l.admit(11_000));
}

test "classify: our input > system input > none" {
    try std.testing.expectEqual(Cause.user_click, classify(50, 5000));
    try std.testing.expectEqual(Cause.user_input, classify(-1, 120));
    try std.testing.expectEqual(Cause.no_user_input, classify(900, 900));
    try std.testing.expectEqual(Cause.no_user_input, classify(-1, -1));
}

test "format names the loser and the cause" {
    var buf: [512]u8 = undefined;
    const s = format(&buf, .{ .kind = "activate", .other_hwnd = 0x1a2b, .other_pid = 42, .other_exe = "Traktor.exe", .last_ui = "eval_js", .last_ui_age_ms = 30, .our_input_age_ms = -1, .sys_input_age_ms = 4000, .suppressed = 3 });
    try std.testing.expect(std.mem.indexOf(u8, s, "(no_user_input)") != null);
    try std.testing.expect(std.mem.indexOf(u8, s, "exe=Traktor.exe") != null);
    try std.testing.expect(std.mem.indexOf(u8, s, "hwnd=0x1a2b") != null);
    try std.testing.expect(std.mem.indexOf(u8, s, "suppressed=3") != null);
    try std.testing.expectEqualStrings("a.exe", baseName("C:\\x\\a.exe"));
}
