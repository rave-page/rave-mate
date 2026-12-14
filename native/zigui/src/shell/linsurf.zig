//! linsurf.zig - native render surfaces in the Linux window (GTK 4), the backend twin of
//! surfaces.zig (DirectComposition). Same page contract: surfaces.js reports `[data-surface]` rects,
//! the CHILD reconciles them (surfplan.zig), the daemon never learns a rect.
//!
//! Widget tree (window → GtkOverlay, no main child):
//!   overlay[0] = GtkFixed "surface layer"   z BELOW, can_target=FALSE, clipped, not measured
//!   overlay[1] = WebKitWebView              z ABOVE, transparent background, measured, gets input
//! Same model as Windows (§4.2): the page draws OVER every surface, so tooltips/modals/smart-select
//! need nothing special; a surface shows through the page's transparent hole.
//!
//! Per surface: two GtkPictures in the layer, DOM order = child order.
//!   bg  = 1x1 solid-colour GdkMemoryTexture stretched over the VISIBLE rect (P2 colour / letterbox)
//!   pic = the producer's current frame, CROPPED to the visible rect by a zero-copy sub-GBytes
//!         (g_bytes_new_from_bytes + stride) - surfgeom.planBlit decides the box, so a half
//!         scrolled-out element crops exactly like Windows, never squashes.
//! Frames: GdkMemoryTexture path only (no GPU handle on this side yet). Producer → presenter is a
//! frameslot.Slot per registry slot: newest-wins, <= 2 frames per surface (see frameslot.zig).
//!
//! Present pump: GLib timeout (16 ms) on the GTK thread, armed only while a surface has a frame
//! source (P3 finding #1: a report-driven present is a frozen picture).
//!
//! Feeders on Linux today: the in-shell TEST PATTERN only (RAVE_MATE_WEBVIEW_TEST_MODE=pattern binds it
//! to every surface whose id starts with "test-"). Real producers (pwcapture, webcam, vfx) need a
//! cross-process transport - see LINUX_SHELL_SURFACES_2026-12-04.md.
//!
//! Every symbol here is dlsym'ed (SApi). A GTK/WebKit lacking any of them disables surfaces at
//! runtime (page stays plain DOM, screenshots answer an error) - never a failed probe.

const std = @import("std");
const wire = @import("wire.zig");
const sync = @import("sync.zig");
const png = @import("png.zig");
const surfreport = @import("surfreport.zig");
const surfgeom = @import("surfgeom.zig");
const surfplan = @import("surfplan.zig");
const frameslot = @import("frameslot.zig");

pub const cap = surfreport.cap;
const gboolean = c_int;
const GSourceFunc = *const fn (?*anyopaque) callconv(.c) gboolean;
const GDestroyNotify = *const fn (?*anyopaque) callconv(.c) void;
pub const GdkRGBA = extern struct { r: f32, g: f32, b: f32, a: f32 };
const GrapheneRect = extern struct { x: f32, y: f32, w: f32, h: f32 };

/// SApi: field name == C symbol name. GTK >= 4.8 (content-fit), WebKitGTK 6.0.
pub const SApi = struct {
    g_timeout_add: *const fn (c_uint, GSourceFunc, ?*anyopaque) callconv(.c) c_uint,
    g_object_ref_sink: *const fn (?*anyopaque) callconv(.c) ?*anyopaque,
    g_object_unref: *const fn (?*anyopaque) callconv(.c) void,
    g_bytes_new: *const fn (?*const anyopaque, usize) callconv(.c) ?*anyopaque,
    g_bytes_new_with_free_func: *const fn (?*const anyopaque, usize, GDestroyNotify, ?*anyopaque) callconv(.c) ?*anyopaque,
    g_bytes_new_from_bytes: *const fn (?*anyopaque, usize, usize) callconv(.c) ?*anyopaque,
    g_bytes_unref: *const fn (?*anyopaque) callconv(.c) void,

    gtk_overlay_new: *const fn () callconv(.c) ?*anyopaque,
    gtk_overlay_add_overlay: *const fn (?*anyopaque, ?*anyopaque) callconv(.c) void,
    gtk_overlay_set_measure_overlay: *const fn (?*anyopaque, ?*anyopaque, gboolean) callconv(.c) void,
    gtk_overlay_set_clip_overlay: *const fn (?*anyopaque, ?*anyopaque, gboolean) callconv(.c) void,
    gtk_fixed_new: *const fn () callconv(.c) ?*anyopaque,
    gtk_fixed_put: *const fn (?*anyopaque, ?*anyopaque, f64, f64) callconv(.c) void,
    gtk_fixed_move: *const fn (?*anyopaque, ?*anyopaque, f64, f64) callconv(.c) void,
    gtk_fixed_remove: *const fn (?*anyopaque, ?*anyopaque) callconv(.c) void,
    gtk_picture_new: *const fn () callconv(.c) ?*anyopaque,
    gtk_picture_set_paintable: *const fn (?*anyopaque, ?*anyopaque) callconv(.c) void,
    gtk_picture_set_content_fit: *const fn (?*anyopaque, c_int) callconv(.c) void,
    gtk_widget_set_size_request: *const fn (?*anyopaque, c_int, c_int) callconv(.c) void,
    gtk_widget_set_can_target: *const fn (?*anyopaque, gboolean) callconv(.c) void,
    gtk_widget_set_visible: *const fn (?*anyopaque, gboolean) callconv(.c) void,
    gtk_widget_insert_before: *const fn (?*anyopaque, ?*anyopaque, ?*anyopaque) callconv(.c) void,
    gtk_widget_get_width: *const fn (?*anyopaque) callconv(.c) c_int,
    gtk_widget_get_height: *const fn (?*anyopaque) callconv(.c) c_int,
    gtk_widget_get_scale_factor: *const fn (?*anyopaque) callconv(.c) c_int,
    gtk_widget_get_native: *const fn (?*anyopaque) callconv(.c) ?*anyopaque,
    gtk_native_get_renderer: *const fn (?*anyopaque) callconv(.c) ?*anyopaque,
    gtk_widget_paintable_new: *const fn (?*anyopaque) callconv(.c) ?*anyopaque,
    gtk_snapshot_new: *const fn () callconv(.c) ?*anyopaque,
    gtk_snapshot_scale: *const fn (?*anyopaque, f32, f32) callconv(.c) void,
    gtk_snapshot_free_to_node: *const fn (?*anyopaque) callconv(.c) ?*anyopaque,
    gdk_paintable_snapshot: *const fn (?*anyopaque, ?*anyopaque, f64, f64) callconv(.c) void,
    gsk_renderer_render_texture: *const fn (?*anyopaque, ?*anyopaque, ?*const GrapheneRect) callconv(.c) ?*anyopaque,
    gsk_render_node_unref: *const fn (?*anyopaque) callconv(.c) void,
    gdk_memory_texture_new: *const fn (c_int, c_int, c_int, ?*anyopaque, usize) callconv(.c) ?*anyopaque,
    gdk_texture_get_width: *const fn (?*anyopaque) callconv(.c) c_int,
    gdk_texture_get_height: *const fn (?*anyopaque) callconv(.c) c_int,
    gdk_texture_download: *const fn (?*anyopaque, [*]u8, usize) callconv(.c) void,

    webkit_web_view_set_background_color: *const fn (?*anyopaque, *const GdkRGBA) callconv(.c) void,
};

pub var sapi: SApi = undefined;
var serr_buf: [160]u8 = undefined;
var serr_len: usize = 0;

/// loadSurf resolves SApi from the already dlopen'ed GTK/WebKit (linshell.load, RTLD_GLOBAL).
/// false = surfaces unavailable on this box; missingSym() says which symbol.
pub fn loadSurf() bool {
    const S = struct {
        var state: u8 = 0; // 0 untried, 1 ok, 2 missing
    };
    if (S.state != 0) return S.state == 1;
    inline for (@typeInfo(SApi).@"struct".fields) |f| {
        const p = std.c.dlsym(null, f.name.ptr) orelse {
            const s = std.fmt.bufPrint(&serr_buf, "{s}", .{f.name}) catch serr_buf[0..0];
            serr_len = s.len;
            S.state = 2;
            return false;
        };
        @field(sapi, f.name) = @ptrCast(@alignCast(p));
    }
    S.state = 1;
    return true;
}

pub fn missingSym() []const u8 {
    return serr_buf[0..serr_len];
}

const content_fit_fill: c_int = 0; // GTK_CONTENT_FIT_FILL
const fmt_b8g8r8a8: c_int = 3; // GDK_MEMORY_B8G8R8A8 (straight; frames are opaque)
const pump_ms: c_uint = 16;

fn releaseBytes(b: *anyopaque) void {
    sapi.g_bytes_unref(b);
}

const Surface = struct {
    id: []u8,
    color: u32,
    bg: *anyopaque, // GtkPicture (ref held)
    pic: *anyopaque, // GtkPicture (ref held)
    // Last report, device px. v* = visible (clipped) rect, f* = full rect.
    vx: i64 = 0,
    vy: i64 = 0,
    vw: i64 = 0,
    vh: i64 = 0,
    fx: i64 = 0,
    fy: i64 = 0,
    fw: i64 = 0,
    fh: i64 = 0,
    dpr: f64 = 1,
    shown: bool = false,
    has_src: bool = false,
    cur: ?frameslot.Frame = null, // presented frame (our ref)
    presented: u64 = 0,
};

pub const Registry = struct {
    gpa: std.mem.Allocator,
    fixed: *anyopaque, // surface layer (GtkFixed)
    items: [cap]?Surface = .{null} ** cap,
    slots: [cap]frameslot.Slot = .{frameslot.Slot.init(releaseBytes)} ** cap,
    /// pattern = RAVE_MATE_WEBVIEW_TEST_MODE=pattern: test-* surfaces get the in-shell generator.
    pattern: bool = false,
    pump_armed: bool = false,
    gen_started: bool = false,
    full_logged: bool = false,
    opened: u64 = 0,
    closed: u64 = 0,

    pub fn init(gpa: std.mem.Allocator, fixed: *anyopaque, pattern: bool) Registry {
        return .{ .gpa = gpa, .fixed = fixed, .pattern = pattern };
    }

    /// apply reconciles one report batch (GTK thread).
    pub fn apply(r: *Registry, reports: []const surfreport.Report, dropped_by_page: u32) void {
        var live: [cap]?[]const u8 = .{null} ** cap;
        for (r.items, 0..) |it, k| live[k] = if (it) |s| s.id else null;
        const p = surfplan.plan(&live, reports);
        for (p.close, 0..) |c, k| {
            if (c) r.close(k);
        }
        for (reports, 0..) |rep, i| {
            if (i >= cap) break;
            const k = p.slot_of[i] orelse continue;
            if (p.is_new[i]) r.open(k, rep) catch continue;
            if (r.items[k]) |*s| place(s, rep);
        }
        if (p.order_changed) r.restack(reports, &p);
        setCanvas(reports.len > 0);
        if ((p.full or dropped_by_page > 0) and !r.full_logged) {
            r.full_logged = true;
            var buf: [128]u8 = undefined;
            wire.errLine(std.fmt.bufPrint(&buf, "rave-shell: surface cap {d} reached - dropping newest [data-surface] (page dropped {d})", .{ cap, dropped_by_page }) catch "rave-shell: surface cap reached");
        }
        r.armPump();
    }

    fn open(r: *Registry, k: usize, rep: surfreport.Report) !void {
        const id = try r.gpa.dupe(u8, rep.id);
        errdefer r.gpa.free(id);
        const bg = sapi.gtk_picture_new() orelse return error.Gtk;
        const pic = sapi.gtk_picture_new() orelse return error.Gtk;
        inline for (.{ bg, pic }) |w| {
            _ = sapi.g_object_ref_sink(w);
            sapi.gtk_picture_set_content_fit(w, content_fit_fill);
            sapi.gtk_widget_set_can_target(w, 0);
            sapi.gtk_widget_set_visible(w, 0);
            sapi.gtk_fixed_put(r.fixed, w, 0, 0);
        }
        r.items[k] = .{ .id = id, .color = rep.color orelse surfreport.hashColor(rep.id), .bg = bg, .pic = pic };
        const s = &r.items[k].?;
        setColor(s, s.color);
        if (r.pattern and std.mem.startsWith(u8, rep.id, "test-")) {
            r.slots[k].activate();
            s.has_src = true;
            r.startGenerator();
        }
        r.opened += 1;
    }

    fn close(r: *Registry, k: usize) void {
        const s = &(r.items[k] orelse return);
        r.slots[k].deactivate();
        if (s.cur) |f| releaseBytes(f.bytes);
        sapi.gtk_fixed_remove(r.fixed, s.bg);
        sapi.gtk_fixed_remove(r.fixed, s.pic);
        sapi.g_object_unref(s.bg);
        sapi.g_object_unref(s.pic);
        r.gpa.free(s.id);
        r.items[k] = null;
        r.closed += 1;
    }

    /// restack moves every surface's widgets to the end of the layer in DOM order (bg, then pic), so
    /// later elements draw over earlier ones. Same-parent insert_before only reorders; positions
    /// (the fixed layout child) survive.
    fn restack(r: *Registry, reports: []const surfreport.Report, p: *const surfplan.Plan) void {
        for (reports, 0..) |_, i| {
            if (i >= cap) break;
            const k = p.slot_of[i] orelse continue;
            const s = &(r.items[k] orelse continue);
            sapi.gtk_widget_insert_before(s.bg, r.fixed, null);
            sapi.gtk_widget_insert_before(s.pic, r.fixed, null);
        }
    }

    /// pump presents the newest frame of every sourced surface. Returns sourced surfaces.
    fn pump(r: *Registry) u32 {
        var n: u32 = 0;
        for (&r.items, 0..) |*it, k| {
            const s = &(it.* orelse continue);
            if (!s.has_src) continue;
            n += 1;
            r.slots[k].want(@intCast(@max(0, s.fw)), @intCast(@max(0, s.fh)));
            const f = r.slots[k].take() orelse continue;
            if (s.cur) |old| releaseBytes(old.bytes);
            s.cur = f;
            s.presented += 1;
            crop(s);
        }
        return n;
    }

    fn armPump(r: *Registry) void {
        if (r.pump_armed) return;
        for (r.items) |it| {
            if (it) |s| if (s.has_src) {
                r.pump_armed = true;
                _ = sapi.g_timeout_add(pump_ms, onPump, r);
                return;
            };
        }
    }

    fn onPump(data: ?*anyopaque) callconv(.c) gboolean {
        const r: *Registry = @ptrCast(@alignCast(data orelse return 0));
        if (r.pump() > 0) return 1;
        r.pump_armed = false;
        return 0;
    }

    /// producerRect = visible rect (device px) of the first surface presenting frames (surface-shot).
    pub fn producerRect(r: *Registry) ?[4]i64 {
        for (r.items) |it| {
            const s = it orelse continue;
            if (!s.has_src or s.presented == 0 or !s.shown) continue;
            return .{ s.vx, s.vy, s.vw, s.vh };
        }
        return null;
    }

    /// stats: one line per surface into the daemon log (stderr), surfaceShot parity with Windows.
    pub fn logSources(r: *Registry) void {
        for (r.items, 0..) |it, k| {
            const s = it orelse continue;
            var buf: [256]u8 = undefined;
            const cw: u32 = if (s.cur) |f| f.w else 0;
            const ch: u32 = if (s.cur) |f| f.h else 0;
            wire.errLine(std.fmt.bufPrint(&buf, "rave-shell: surface {s} src={} frame {d}x{d} presented {d} put {d} dropped {d} visible {d}x{d}", .{
                s.id, s.has_src, cw, ch, s.presented, r.slots[k].put_count, r.slots[k].dropped, s.vw, s.vh,
            }) catch continue);
        }
    }

    pub fn count(r: *const Registry) u32 {
        var n: u32 = 0;
        for (r.items) |it| n += @intFromBool(it != null);
        return n;
    }

    fn startGenerator(r: *Registry) void {
        if (r.gen_started) return;
        r.gen_started = true;
        _ = std.Thread.spawn(.{}, patternThread, .{r}) catch {
            r.gen_started = false;
        };
    }
};

fn setColor(s: *Surface, color: u32) void {
    const px = [4]u8{ @truncate(color), @truncate(color >> 8), @truncate(color >> 16), 255 }; // BGRA
    const b = sapi.g_bytes_new(&px, 4) orelse return;
    defer sapi.g_bytes_unref(b);
    const tex = sapi.gdk_memory_texture_new(1, 1, fmt_b8g8r8a8, b, 4) orelse return;
    sapi.gtk_picture_set_paintable(s.bg, tex);
    sapi.g_object_unref(tex);
}

fn toLog(v: i64, dpr: f64) f64 {
    return @as(f64, @floatFromInt(v)) / dpr;
}

fn sizeLog(v: i64, dpr: f64) c_int {
    return @intFromFloat(@max(1, @round(@as(f64, @floatFromInt(v)) / dpr)));
}

/// place applies one report: device px → GTK logical px (page CSS px == widget px at zoom 1).
fn place(s: *Surface, rep: surfreport.Report) void {
    s.vx = @intFromFloat(@round(rep.x));
    s.vy = @intFromFloat(@round(rep.y));
    s.vw = @intFromFloat(@max(0, @round(rep.w)));
    s.vh = @intFromFloat(@max(0, @round(rep.h)));
    s.fx = @intFromFloat(@round(rep.fx));
    s.fy = @intFromFloat(@round(rep.fy));
    s.fw = @intFromFloat(@max(0, @round(rep.fw)));
    s.fh = @intFromFloat(@max(0, @round(rep.fh)));
    s.dpr = rep.dpr;
    const color = rep.color orelse s.color;
    if (color != s.color) {
        s.color = color;
        setColor(s, color);
    }
    const show = rep.vis and s.vw > 0 and s.vh > 0;
    if (!show) {
        if (s.shown) {
            sapi.gtk_widget_set_visible(s.bg, 0);
            sapi.gtk_widget_set_visible(s.pic, 0);
            s.shown = false;
        }
        return;
    }
    sapi.gtk_widget_set_size_request(s.bg, sizeLog(s.vw, s.dpr), sizeLog(s.vh, s.dpr));
    moveIn(s.bg, toLog(s.vx, s.dpr), toLog(s.vy, s.dpr));
    sapi.gtk_widget_set_visible(s.bg, 1);
    s.shown = true;
    crop(s);
}

var page: ?*anyopaque = null; // the webview above the layer
var canvas_clear: ?bool = null;

/// setCanvas makes the page canvas transparent (a surface shows through) or opaque app-black.
fn setCanvas(clear: bool) void {
    const wv = page orelse return;
    if (canvas_clear == clear) return;
    canvas_clear = clear;
    const c: f32 = 10.0 / 255.0; // --background #0a0a0a
    sapi.webkit_web_view_set_background_color(wv, &.{ .r = c, .g = c, .b = c, .a = if (clear) 0 else 1 });
}

var layer: ?*anyopaque = null; // the one GtkFixed (one window per child process)

fn moveIn(w: *anyopaque, x: f64, y: f64) void {
    sapi.gtk_fixed_move(layer, w, x, y);
}

/// crop shows the visible part of the current frame: a sub-GBytes view at the planBlit box, no copy.
fn crop(s: *Surface) void {
    const f = s.cur orelse return;
    if (!s.shown) return;
    const b = surfgeom.planBlit(f.w, f.h, s.fx, s.fy, s.fw, s.fh, s.vx, s.vy, s.vw, s.vh) orelse {
        sapi.gtk_widget_set_visible(s.pic, 0);
        return;
    };
    const stride: usize = @as(usize, f.w) * 4;
    const off: usize = @as(usize, b.sy) * stride + @as(usize, b.sx) * 4;
    const len: usize = (@as(usize, b.sh) - 1) * stride + @as(usize, b.sw) * 4;
    const sub = sapi.g_bytes_new_from_bytes(f.bytes, off, len) orelse return;
    defer sapi.g_bytes_unref(sub);
    const tex = sapi.gdk_memory_texture_new(@intCast(b.sw), @intCast(b.sh), fmt_b8g8r8a8, sub, stride) orelse return;
    sapi.gtk_picture_set_paintable(s.pic, tex);
    sapi.g_object_unref(tex);
    sapi.gtk_widget_set_size_request(s.pic, sizeLog(b.sw, s.dpr), sizeLog(b.sh, s.dpr));
    moveIn(s.pic, toLog(s.vx + b.dx, s.dpr), toLog(s.vy + b.dy, s.dpr));
    sapi.gtk_widget_set_visible(s.pic, 1);
}

// ── window integration ──

/// Layer is what linshell needs to host surfaces: the overlay to set as the window child, and the
/// registry the page's reports go to.
pub const Layer = struct { overlay: *anyopaque, reg: *Registry };

/// build stacks the surface layer under the webview inside a GtkOverlay and makes the webview
/// transparent (GTK thread). null = surfaces unavailable; the caller keeps the plain webview child.
pub fn build(gpa: std.mem.Allocator, webview: *anyopaque, pattern: bool) ?Layer {
    if (!loadSurf()) return null;
    const ov = sapi.gtk_overlay_new() orelse return null;
    const fx = sapi.gtk_fixed_new() orelse return null;
    sapi.gtk_widget_set_can_target(fx, 0);
    sapi.gtk_overlay_add_overlay(ov, fx);
    sapi.gtk_overlay_set_clip_overlay(ov, fx, 1);
    sapi.gtk_overlay_add_overlay(ov, webview);
    sapi.gtk_overlay_set_measure_overlay(ov, webview, 1);
    // The page canvas goes transparent only while a surface exists (setCanvas, from apply): an
    // always-transparent webview left unpainted black holes on a page with no surface at all
    // (WebKitGTK 2.54, Live tab, 2026-12-14).
    page = webview;
    setCanvas(false);
    const reg = gpa.create(Registry) catch return null;
    reg.* = Registry.init(gpa, fx, pattern);
    layer = fx;
    return .{ .overlay = ov, .reg = reg };
}

// ── test pattern generator (RAVE_MATE_WEBVIEW_TEST_MODE=pattern) ──
// A stand-in producer on its OWN thread: renders each active slot at the slot's wanted size and
// put()s it - the exact contract a real feeder honours, so the pump/crop/drop path is exercised.

/// pattern_ms: generator cadence (~30 fps).
const pattern_ms: u32 = 33;

fn freeData(p: ?*anyopaque) callconv(.c) void {
    std.c.free(p);
}

fn patternThread(r: *Registry) void {
    var seq: u64 = 0;
    while (true) {
        seq += 1;
        for (&r.slots) |*sl| {
            if (!sl.active.load(.acquire)) continue;
            const wh = sl.wanted();
            if (wh[0] == 0 or wh[1] == 0) continue;
            const n: usize = @as(usize, wh[0]) * wh[1] * 4;
            const raw = std.c.malloc(n) orelse continue;
            const px: [*]u8 = @ptrCast(raw);
            renderPattern(px[0..n], wh[0], wh[1], seq);
            const b = sapi.g_bytes_new_with_free_func(raw, n, freeData, raw) orelse {
                std.c.free(raw);
                continue;
            };
            sl.put(.{ .bytes = b, .w = wh[0], .h = wh[1], .seq = seq });
        }
        sync.sleepMs(pattern_ms);
    }
}

/// Pattern colours (RGB). Quadrants are what the e2e samples; the bar moves so successive frames
/// differ (a frozen picture is detectable).
pub const q_tl: u32 = 0xff0000;
pub const q_tr: u32 = 0x00ff00;
pub const q_bl: u32 = 0x0000ff;
pub const q_br: u32 = 0xffffff;
pub const bar: u32 = 0xffff00;

/// renderPattern writes BGRA: four quadrants + a yellow bar (8 px) sweeping x in the middle band
/// (rows [h*7/16, h*9/16)) one step per frame.
pub fn renderPattern(px: []u8, w: u32, h: u32, seq: u64) void {
    const bx: u32 = if (w > 8) @intCast((seq * 4) % (w - 8)) else 0;
    var y: u32 = 0;
    while (y < h) : (y += 1) {
        const band = y >= h * 7 / 16 and y < h * 9 / 16;
        var x: u32 = 0;
        while (x < w) : (x += 1) {
            var c: u32 = if (y < h / 2) (if (x < w / 2) q_tl else q_tr) else (if (x < w / 2) q_bl else q_br);
            if (band and x >= bx and x < bx + 8) c = bar;
            const o = (@as(usize, y) * w + x) * 4;
            px[o] = @truncate(c);
            px[o + 1] = @truncate(c >> 8);
            px[o + 2] = @truncate(c >> 16);
            px[o + 3] = 255;
        }
    }
}

// ── screenshot (PSH1 screenshot / surface-shot) ──

/// Shot is a downloaded window image: premultiplied BGRA, stride w*4, device px of the overlay
/// (= page client area; Windows crops against the window rect incl. frame - see the devnote).
pub const Shot = struct { px: []u8, w: u32, h: u32 };

/// snapshot renders the overlay (surface layer + webview, exactly what GTK composites) into a
/// texture via its WidgetPaintable and the window's own GskRenderer, then downloads it. GTK thread.
pub fn snapshot(gpa: std.mem.Allocator, overlay: *anyopaque) error{ Gtk, OutOfMemory }!Shot {
    const lw = sapi.gtk_widget_get_width(overlay);
    const lh = sapi.gtk_widget_get_height(overlay);
    if (lw <= 0 or lh <= 0) return error.Gtk;
    const scale: f32 = @floatFromInt(@max(1, sapi.gtk_widget_get_scale_factor(overlay)));
    const native = sapi.gtk_widget_get_native(overlay) orelse return error.Gtk;
    const renderer = sapi.gtk_native_get_renderer(native) orelse return error.Gtk;
    const paintable = sapi.gtk_widget_paintable_new(overlay) orelse return error.Gtk;
    defer sapi.g_object_unref(paintable);
    const snap = sapi.gtk_snapshot_new() orelse return error.Gtk;
    sapi.gtk_snapshot_scale(snap, scale, scale);
    sapi.gdk_paintable_snapshot(paintable, snap, @floatFromInt(lw), @floatFromInt(lh));
    const node = sapi.gtk_snapshot_free_to_node(snap) orelse return error.Gtk;
    defer sapi.gsk_render_node_unref(node);
    const vp: GrapheneRect = .{ .x = 0, .y = 0, .w = @as(f32, @floatFromInt(lw)) * scale, .h = @as(f32, @floatFromInt(lh)) * scale };
    const tex = sapi.gsk_renderer_render_texture(renderer, node, &vp) orelse return error.Gtk;
    defer sapi.g_object_unref(tex);
    const tw: u32 = @intCast(@max(0, sapi.gdk_texture_get_width(tex)));
    const th: u32 = @intCast(@max(0, sapi.gdk_texture_get_height(tex)));
    if (tw == 0 or th == 0) return error.Gtk;
    const px = try gpa.alloc(u8, @as(usize, tw) * th * 4);
    sapi.gdk_texture_download(tex, px.ptr, @as(usize, tw) * 4);
    return .{ .px = px, .w = tw, .h = th };
}

/// encodeCrop turns a Shot into PNG bytes, cropped to (x,y,w,h); w<=0 or h<=0 = whole image.
/// Premultiplied BGRA composited over black = the RGB the window shows. Pure.
pub fn encodeCrop(gpa: std.mem.Allocator, s: Shot, x: i64, y: i64, w: i64, h: i64) ![]u8 {
    const fw: i64 = s.w;
    const fh: i64 = s.h;
    var cx: i64 = 0;
    var cy: i64 = 0;
    var cw: i64 = fw;
    var ch: i64 = fh;
    if (w > 0 and h > 0) {
        cx = @max(0, @min(x, fw));
        cy = @max(0, @min(y, fh));
        cw = @max(0, @min(x + w, fw) - cx);
        ch = @max(0, @min(y + h, fh) - cy);
        if (cw == 0 or ch == 0) return error.EmptyRegion;
    }
    const out = try gpa.alloc(u8, @as(usize, @intCast(cw * ch)) * 3);
    defer gpa.free(out);
    var row: i64 = 0;
    while (row < ch) : (row += 1) {
        var col: i64 = 0;
        while (col < cw) : (col += 1) {
            const src: usize = @intCast(((cy + row) * fw + (cx + col)) * 4);
            const dst: usize = @intCast((row * cw + col) * 3);
            out[dst] = s.px[src + 2];
            out[dst + 1] = s.px[src + 1];
            out[dst + 2] = s.px[src];
        }
    }
    return png.encodeRGB(gpa, out, @intCast(cw), @intCast(ch));
}

/// writeFile writes bytes to path (POSIX, 0644, truncate). Returns an error message or null.
pub fn writeFile(gpa: std.mem.Allocator, path: []const u8, bytes: []const u8) ?[]const u8 {
    const z = gpa.dupeZ(u8, path) catch return "out of memory";
    defer gpa.free(z);
    const fd = std.c.open(z.ptr, .{ .ACCMODE = .WRONLY, .CREAT = true, .TRUNC = true, .CLOEXEC = true }, @as(std.c.mode_t, 0o644));
    if (fd < 0) return "create file failed";
    defer _ = std.c.close(fd);
    var off: usize = 0;
    while (off < bytes.len) {
        const n = std.c.write(fd, bytes.ptr + off, @min(bytes.len - off, 1 << 20));
        if (n < 0) {
            if (std.c.errno(n) == .INTR) continue;
            return "write failed";
        }
        if (n == 0) return "write failed";
        off += @intCast(n);
    }
    return null;
}

test "renderPattern: quadrant colours + moving bar" {
    const w = 64;
    const h = 32;
    var a: [w * h * 4]u8 = undefined;
    var b: [w * h * 4]u8 = undefined;
    renderPattern(&a, w, h, 1);
    renderPattern(&b, w, h, 2);
    const at = struct {
        fn f(px: []const u8, x: u32, y: u32) u32 {
            const o = (y * w + x) * 4;
            return (@as(u32, px[o + 2]) << 16) | (@as(u32, px[o + 1]) << 8) | px[o];
        }
    }.f;
    try std.testing.expectEqual(q_tl, at(&a, 4, 2));
    try std.testing.expectEqual(q_tr, at(&a, 60, 2));
    try std.testing.expectEqual(q_bl, at(&a, 4, 30));
    try std.testing.expectEqual(q_br, at(&a, 60, 30));
    try std.testing.expect(!std.mem.eql(u8, &a, &b)); // successive frames differ
}

test "encodeCrop: crop + BGRA premultiplied to RGB" {
    var px = [_]u8{ 1, 2, 3, 255, 10, 20, 30, 255, 40, 50, 60, 255, 70, 80, 90, 255 }; // 2x2 BGRA
    const enc = try encodeCrop(std.testing.allocator, .{ .px = &px, .w = 2, .h = 2 }, 1, 1, 1, 1);
    defer std.testing.allocator.free(enc);
    try std.testing.expect(std.mem.startsWith(u8, enc, "\x89PNG"));
    try std.testing.expectError(error.EmptyRegion, encodeCrop(std.testing.allocator, .{ .px = &px, .w = 2, .h = 2 }, 5, 5, 1, 1));
}

test {
    _ = surfplan;
    _ = frameslot;
}
