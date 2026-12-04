//! frameslot.zig - one surface's producer→presenter hand-off on Linux: a NEWEST-WINS single slot.
//! Pure (no GTK); the frame handle's release is injected so tests can count it.
//!
//! BOUND: the slot holds at most ONE pending frame; the presenter holds at most ONE current frame
//! (the picture on screen). So per surface: <= 2 frames, <= 2 * max_px * 4 bytes (66 MiB at the
//! 3840x2160 cap; 4.1 MB at 1280x400). Policy: put() REPLACES an unread pending frame and releases it
//! (drop-oldest / newest-wins); the producer never blocks on the presenter and nothing queues.
//! The want geometry flows the other way (presenter → producer), so a producer renders at the
//! element's FULL rect in device px and the present stays a 1:1 crop (surfgeom.planBlit).

const std = @import("std");
const sync = @import("sync.zig");

/// max_dim / max_px cap the geometry a producer is asked for (and may publish).
pub const max_dim: u32 = 4096;
pub const max_px: u64 = 3840 * 2160;

/// Frame is one producer picture: tightly packed BGRA rows (stride w*4), opaque.
pub const Frame = struct {
    /// bytes is the backend's refcounted buffer (GBytes* on Linux).
    bytes: *anyopaque,
    w: u32,
    h: u32,
    seq: u64,
};

pub const ReleaseFn = *const fn (*anyopaque) void;

/// clampWant bounds a requested geometry: 0 stays 0 (= nothing wanted), dims <= max_dim, area <=
/// max_px (scaled down keeping aspect).
pub fn clampWant(w: u32, h: u32) [2]u32 {
    if (w == 0 or h == 0) return .{ 0, 0 };
    var cw: u32 = @min(w, max_dim);
    var ch: u32 = @min(h, max_dim);
    const area: u64 = @as(u64, cw) * ch;
    if (area > max_px) {
        const f = @sqrt(@as(f64, @floatFromInt(max_px)) / @as(f64, @floatFromInt(area)));
        cw = @max(1, @as(u32, @intFromFloat(@floor(@as(f64, @floatFromInt(cw)) * f))));
        ch = @max(1, @as(u32, @intFromFloat(@floor(@as(f64, @floatFromInt(ch)) * f))));
    }
    return .{ cw, ch };
}

pub const Slot = struct {
    mu: sync.Lock = .{},
    pending: ?Frame = null,
    release: ReleaseFn,
    /// active = a surface is bound to this slot; a producer feeds only active slots.
    active: std.atomic.Value(bool) = .init(false),
    want_w: std.atomic.Value(u32) = .init(0),
    want_h: std.atomic.Value(u32) = .init(0),
    put_count: u64 = 0,
    dropped: u64 = 0,

    pub fn init(release: ReleaseFn) Slot {
        return .{ .release = release };
    }

    /// put publishes f, releasing any unread older frame (newest-wins). Never blocks on the reader
    /// beyond the slot lock (held for a pointer swap). A frame arriving for an inactive slot is
    /// released at once.
    pub fn put(s: *Slot, f: Frame) void {
        s.mu.lock();
        if (!s.active.load(.acquire)) {
            s.mu.unlock();
            s.release(f.bytes);
            return;
        }
        const old = s.pending;
        s.pending = f;
        s.put_count += 1;
        if (old != null) s.dropped += 1;
        s.mu.unlock();
        if (old) |o| s.release(o.bytes);
    }

    /// take hands the newest pending frame to the presenter (which now owns its reference).
    pub fn take(s: *Slot) ?Frame {
        s.mu.lock();
        defer s.mu.unlock();
        const f = s.pending;
        s.pending = null;
        return f;
    }

    /// want records the presenter's full rect (device px), clamped.
    pub fn want(s: *Slot, w: u32, h: u32) void {
        const c = clampWant(w, h);
        s.want_w.store(c[0], .release);
        s.want_h.store(c[1], .release);
    }

    pub fn wanted(s: *Slot) [2]u32 {
        return .{ s.want_w.load(.acquire), s.want_h.load(.acquire) };
    }

    pub fn activate(s: *Slot) void {
        s.mu.lock();
        defer s.mu.unlock();
        s.put_count = 0;
        s.dropped = 0;
        s.active.store(true, .release);
    }

    /// deactivate unbinds the slot and releases its pending frame (surface closed).
    pub fn deactivate(s: *Slot) void {
        s.mu.lock();
        s.active.store(false, .release);
        s.want_w.store(0, .release);
        s.want_h.store(0, .release);
        const old = s.pending;
        s.pending = null;
        s.mu.unlock();
        if (old) |o| s.release(o.bytes);
    }
};

// ── tests ──

var t_released: u32 = 0;
fn tRelease(_: *anyopaque) void {
    t_released += 1;
}
var t_buf: [4]u8 = undefined;
fn tf(seq: u64) Frame {
    return .{ .bytes = @ptrCast(&t_buf), .w = 1, .h = 1, .seq = seq };
}

test "slot: newest-wins, drop counted, older released" {
    t_released = 0;
    var s = Slot.init(tRelease);
    s.activate();
    s.put(tf(1));
    s.put(tf(2));
    s.put(tf(3));
    try std.testing.expectEqual(@as(u32, 2), t_released);
    try std.testing.expectEqual(@as(u64, 2), s.dropped);
    try std.testing.expectEqual(@as(u64, 3), s.take().?.seq);
    try std.testing.expect(s.take() == null);
}

test "slot: inactive slot releases on put; deactivate releases pending" {
    t_released = 0;
    var s = Slot.init(tRelease);
    s.put(tf(1));
    try std.testing.expectEqual(@as(u32, 1), t_released);
    s.activate();
    s.want(640, 360);
    s.put(tf(2));
    s.deactivate();
    try std.testing.expectEqual(@as(u32, 2), t_released);
    try std.testing.expect(s.take() == null);
    try std.testing.expectEqual([2]u32{ 0, 0 }, s.wanted());
}

test "clampWant bounds dims and area" {
    try std.testing.expectEqual([2]u32{ 0, 0 }, clampWant(0, 100));
    try std.testing.expectEqual([2]u32{ 800, 600 }, clampWant(800, 600));
    const c = clampWant(8000, 8000);
    try std.testing.expect(c[0] <= max_dim and c[1] <= max_dim);
    try std.testing.expect(@as(u64, c[0]) * c[1] <= max_px);
    const d = clampWant(4096, 4096);
    try std.testing.expect(@as(u64, d[0]) * d[1] <= max_px and d[0] == d[1]);
}
