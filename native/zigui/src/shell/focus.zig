//! Focus policy (2026-12-03 live-set focus steal, .devnotes/FOCUS_STEAL_2026-12-04.md): only a
//! USER-initiated show (daemon sends `show {activate:true}`: tray, second instance, ctl show,
//! user-started launch) takes the foreground. Everything else reveals in place without
//! activation. Mirror of internal/webui/focuspolicy.go.

pub const sw_show: i32 = 5; // activates
pub const sw_showna: i32 = 8; // current state, no activation (a minimized window stays minimized)
pub const sw_restore: i32 = 9; // activates + un-minimizes

pub const Show = struct { sw: i32, foreground: bool };

/// showMode maps a show request to the ShowWindow command + whether to SetForegroundWindow.
pub fn showMode(activate: bool, iconic: bool) Show {
    if (!activate) return .{ .sw = sw_showna, .foreground = false };
    return .{ .sw = if (iconic) sw_restore else sw_show, .foreground = true };
}

test "background show never activates or un-minimizes" {
    const std = @import("std");
    for ([_]bool{ false, true }) |iconic| {
        const m = showMode(false, iconic);
        try std.testing.expect(!m.foreground);
        try std.testing.expectEqual(sw_showna, m.sw);
    }
}

test "user show foregrounds and restores a minimized window" {
    const std = @import("std");
    try std.testing.expectEqual(Show{ .sw = sw_show, .foreground = true }, showMode(true, false));
    try std.testing.expectEqual(Show{ .sw = sw_restore, .foreground = true }, showMode(true, true));
}
