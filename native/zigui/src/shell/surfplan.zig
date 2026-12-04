//! surfplan.zig - pure reconcile of a reported surface set against the live registry slots (the
//! lifecycle half of surfaces.zig's Registry.apply, minus any presenter). Linux (linsurf.zig)
//! executes the plan with GTK widgets; the rules match the Windows registry: appearance = open,
//! disappearance = close, never open a surface for a hidden element, cap 8 drop-NEWEST, z = DOM order
//! restacked only when the SET changed.

const std = @import("std");
const surfreport = @import("surfreport.zig");

pub const cap = surfreport.cap;
pub const Report = surfreport.Report;

pub const Plan = struct {
    /// slot_of[i] = registry slot for reports[i]; null = skipped (empty id, hidden-and-new, or
    /// dropped past the cap).
    slot_of: [cap]?u8 = .{null} ** cap,
    /// is_new[i] = reports[i] opens a surface in slot_of[i].
    is_new: [cap]bool = .{false} ** cap,
    /// close[k] = slot k's surface is gone from the report and must be torn down.
    close: [cap]bool = .{false} ** cap,
    order_changed: bool = false,
    /// full = at least one new surface found no free slot (drop-newest).
    full: bool = false,
};

/// plan reconciles reports (document order, <= cap) against live ids (slot k = null when free).
/// Opens take only slots free BEFORE this batch - closes happen after, exactly like the Windows
/// registry, so a ninth new element in the same batch as a removal is still dropped.
pub fn plan(live: *const [cap]?[]const u8, reports: []const Report) Plan {
    var p: Plan = .{};
    var seen = [_]bool{false} ** cap;
    var taken = [_]bool{false} ** cap;
    for (live, 0..) |id, k| taken[k] = id != null;
    var new_ids: [cap]?[]const u8 = .{null} ** cap; // ids opened in this batch, by slot
    for (reports, 0..) |rep, i| {
        if (i >= cap) break;
        if (rep.id.len == 0) continue;
        if (find(live, rep.id) orelse find(&new_ids, rep.id)) |k| {
            seen[k] = true;
            p.slot_of[i] = @intCast(k);
            continue;
        }
        if (!rep.vis) continue;
        const k = for (taken, 0..) |t, kk| {
            if (!t) break kk;
        } else {
            p.full = true;
            continue;
        };
        taken[k] = true;
        seen[k] = true;
        new_ids[k] = rep.id;
        p.slot_of[i] = @intCast(k);
        p.is_new[i] = true;
        p.order_changed = true;
    }
    for (live, 0..) |id, k| {
        if (id != null and !seen[k]) {
            p.close[k] = true;
            p.order_changed = true;
        }
    }
    return p;
}

fn find(ids: *const [cap]?[]const u8, id: []const u8) ?usize {
    for (ids, 0..) |x, k| {
        if (x) |s| {
            if (std.mem.eql(u8, s, id)) return k;
        }
    }
    return null;
}

fn tr(id: []const u8, vis: bool) Report {
    return .{ .id = id, .x = 0, .y = 0, .w = 10, .h = 10, .fx = 0, .fy = 0, .fw = 10, .fh = 10, .vis = vis, .dpr = 1, .color = null };
}

test "plan: open, keep, close, reorder only on set change" {
    var live: [cap]?[]const u8 = .{null} ** cap;
    var p = plan(&live, &.{ tr("a", true), tr("b", true) });
    try std.testing.expect(p.is_new[0] and p.is_new[1] and p.order_changed);
    try std.testing.expectEqual(@as(?u8, 0), p.slot_of[0]);
    try std.testing.expectEqual(@as(?u8, 1), p.slot_of[1]);
    live[0] = "a";
    live[1] = "b";
    p = plan(&live, &.{ tr("a", true), tr("b", false) }); // b hidden but still present = kept
    try std.testing.expect(!p.order_changed and !p.close[0] and !p.close[1]);
    try std.testing.expectEqual(@as(?u8, 1), p.slot_of[1]);
    p = plan(&live, &.{tr("b", true)}); // a gone
    try std.testing.expect(p.close[0] and !p.close[1] and p.order_changed);
    try std.testing.expectEqual(@as(?u8, 1), p.slot_of[0]);
}

test "plan: hidden new element never opens; empty id skipped; duplicate id shares a slot" {
    const live: [cap]?[]const u8 = .{null} ** cap;
    const p = plan(&live, &.{ tr("h", false), tr("", true), tr("d", true), tr("d", true) });
    try std.testing.expect(p.slot_of[0] == null and p.slot_of[1] == null);
    try std.testing.expectEqual(p.slot_of[2], p.slot_of[3]);
    try std.testing.expect(p.is_new[2] and !p.is_new[3]);
}

test "plan: cap 8 drop-newest; a same-batch close does not free a slot" {
    var live: [cap]?[]const u8 = undefined;
    const names = [_][]const u8{ "s0", "s1", "s2", "s3", "s4", "s5", "s6", "s7" };
    for (&live, names) |*l, n| l.* = n;
    var reps: [cap]Report = undefined;
    for (&reps, 0..) |*r, i| r.* = tr(names[i], true);
    reps[7] = tr("s8", true); // s7 vanished, s8 appeared in the same batch
    const p = plan(&live, &reps);
    try std.testing.expect(p.full);
    try std.testing.expect(p.slot_of[7] == null);
    try std.testing.expect(p.close[7]);
}
