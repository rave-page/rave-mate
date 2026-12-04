//! Linux window host for rave-shell: GTK 4 + WebKitGTK 6.0, Wayland-first (X11 via GDK when that
//! is the session). Same surface to main.zig as winshell.zig (Shell, start, postUi, postAct,
//! setStreaming, terminate, capture, surfaceShot, surfaceTest) behind the unchanged PSH1 wire.
//!
//! Every GTK/GLib/WebKit/JSC symbol is dlopen'ed at runtime (Api below), never linked: the nightly
//! rave-mate binary embeds this child, and a box WITHOUT WebKitGTK must still run the headless
//! service - it just reports `--probe` failure and the daemon never offers a window. The probe
//! resolves the SAME symbol table the window uses, so "probe ok" means every call below exists.
//!
//! Threads: the main thread reads PSH1 frames (main.zig); ONE GTK thread owns every GTK object
//! (gtk_init_check, window, webview, GMainLoop) - other threads reach it only via g_idle_add, which
//! is thread-safe; the act worker drains page acts (winshell parity).
//!
//! Native render surfaces: linsurf.zig (GtkOverlay: surface layer UNDER a transparent webview), fed
//! by surfaces.js exactly like Windows. Screenshot / surface-shot render the composited overlay via
//! GSK (linsurf.snapshot) to the same PNG path contract. A GTK/WebKit lacking a surface symbol
//! degrades to the old behaviour (no surfaces runtime, [data-surface] stays DOM, shotres error).
//! Streaming priority is recorded only.
//!
//! Close: closeDetaches (Linux attach) = the window is destroyed, `closed` is emitted and the child
//! waits for the daemon's stop; otherwise close hides (close-to-tray parity, emits win{hidden}).

const std = @import("std");
const wire = @import("wire.zig");
const sync = @import("sync.zig");
const linsurf = @import("linsurf.zig");
const surfreport = @import("surfreport.zig");

// ── dlopen'ed API ────────────────────────────────────────────────────────────

const gboolean = c_int;
const GCallback = *const fn () callconv(.c) void;
const GSourceFunc = *const fn (?*anyopaque) callconv(.c) gboolean;

/// Libraries in dependency order; each is opened RTLD_NOW|RTLD_GLOBAL so dlsym(RTLD_DEFAULT) finds
/// every symbol. Sonames = the WebKitGTK 6.0 (GTK 4) ABI (Arch `webkitgtk-6.0`, Debian
/// `libwebkitgtk-6.0-4`).
pub const libs = [_][:0]const u8{
    "libglib-2.0.so.0",
    "libgobject-2.0.so.0",
    "libgtk-4.so.1",
    "libjavascriptcoregtk-6.0.so.1",
    "libwebkitgtk-6.0.so.4",
};

/// Api: field name == C symbol name (resolved by name in load()).
const Api = struct {
    g_main_loop_new: *const fn (?*anyopaque, gboolean) callconv(.c) ?*anyopaque,
    g_main_loop_run: *const fn (?*anyopaque) callconv(.c) void,
    g_main_loop_quit: *const fn (?*anyopaque) callconv(.c) void,
    g_idle_add: *const fn (GSourceFunc, ?*anyopaque) callconv(.c) c_uint,
    g_timeout_add: *const fn (c_uint, GSourceFunc, ?*anyopaque) callconv(.c) c_uint,
    g_free: *const fn (?*anyopaque) callconv(.c) void,
    g_set_prgname: *const fn ([*:0]const u8) callconv(.c) void,
    g_set_application_name: *const fn ([*:0]const u8) callconv(.c) void,
    g_signal_connect_data: *const fn (?*anyopaque, [*:0]const u8, GCallback, ?*anyopaque, ?*anyopaque, c_int) callconv(.c) c_ulong,

    gtk_init_check: *const fn () callconv(.c) gboolean,
    gtk_get_major_version: *const fn () callconv(.c) c_uint,
    gtk_get_minor_version: *const fn () callconv(.c) c_uint,
    gtk_get_micro_version: *const fn () callconv(.c) c_uint,
    gtk_window_new: *const fn () callconv(.c) ?*anyopaque,
    gtk_window_set_title: *const fn (?*anyopaque, [*:0]const u8) callconv(.c) void,
    gtk_window_set_default_size: *const fn (?*anyopaque, c_int, c_int) callconv(.c) void,
    gtk_window_set_child: *const fn (?*anyopaque, ?*anyopaque) callconv(.c) void,
    gtk_window_set_icon_name: *const fn (?*anyopaque, [*:0]const u8) callconv(.c) void,
    gtk_window_present: *const fn (?*anyopaque) callconv(.c) void,
    gtk_window_destroy: *const fn (?*anyopaque) callconv(.c) void,
    gtk_window_close: *const fn (?*anyopaque) callconv(.c) void,
    gtk_window_is_active: *const fn (?*anyopaque) callconv(.c) gboolean,
    gtk_widget_set_visible: *const fn (?*anyopaque, gboolean) callconv(.c) void,

    jsc_value_to_string: *const fn (?*anyopaque) callconv(.c) ?[*:0]u8,

    webkit_get_major_version: *const fn () callconv(.c) c_uint,
    webkit_get_minor_version: *const fn () callconv(.c) c_uint,
    webkit_get_micro_version: *const fn () callconv(.c) c_uint,
    webkit_web_view_new: *const fn () callconv(.c) ?*anyopaque,
    webkit_web_view_get_user_content_manager: *const fn (?*anyopaque) callconv(.c) ?*anyopaque,
    webkit_web_view_get_settings: *const fn (?*anyopaque) callconv(.c) ?*anyopaque,
    webkit_web_view_load_html: *const fn (?*anyopaque, [*:0]const u8, ?[*:0]const u8) callconv(.c) void,
    webkit_web_view_evaluate_javascript: *const fn (?*anyopaque, [*]const u8, isize, ?[*:0]const u8, ?[*:0]const u8, ?*anyopaque, ?*anyopaque, ?*anyopaque) callconv(.c) void,
    webkit_settings_set_enable_developer_extras: *const fn (?*anyopaque, gboolean) callconv(.c) void,
    webkit_settings_set_hardware_acceleration_policy: *const fn (?*anyopaque, c_int) callconv(.c) void,
    webkit_user_content_manager_register_script_message_handler: *const fn (?*anyopaque, [*:0]const u8, ?[*:0]const u8) callconv(.c) gboolean,
    webkit_user_content_manager_add_script: *const fn (?*anyopaque, ?*anyopaque) callconv(.c) void,
    webkit_user_script_new: *const fn ([*:0]const u8, c_int, c_int, ?*const anyopaque, ?*const anyopaque) callconv(.c) ?*anyopaque,
    webkit_user_script_unref: *const fn (?*anyopaque) callconv(.c) void,
};

// WebKitGTK 6.0 enums (WebKitUserContentManager.h / WebKitSettings.h, 2022 GLib API).
const inject_top_frame: c_int = 1; // WEBKIT_USER_CONTENT_INJECT_TOP_FRAME
const inject_at_document_start: c_int = 0; // WEBKIT_USER_SCRIPT_INJECT_AT_DOCUMENT_START
const hw_accel_always: c_int = 0; // WEBKIT_HARDWARE_ACCELERATION_POLICY_ALWAYS (6.0 has no ON_DEMAND)
const hw_accel_never: c_int = 1; // WEBKIT_HARDWARE_ACCELERATION_POLICY_NEVER

var api: Api = undefined;
var err_buf: [512]u8 = undefined;
var err_len: usize = 0;

fn setErr(comptime fmt: []const u8, args: anytype) void {
    const s = std.fmt.bufPrint(&err_buf, fmt, args) catch err_buf[0..];
    err_len = s.len;
}

/// loadError is the last load() failure (dlerror text / missing symbol).
pub fn loadError() []const u8 {
    return err_buf[0..err_len];
}

/// load dlopens libs and resolves Api. Idempotent.
pub fn load() !void {
    const S = struct {
        var done = false;
    };
    if (S.done) return;
    for (libs) |name| {
        if (std.c.dlopen(name.ptr, .{ .NOW = true, .GLOBAL = true }) == null) {
            const e = std.c.dlerror();
            setErr("{s}", .{if (e) |p| std.mem.span(p) else name});
            return error.LibraryMissing;
        }
    }
    inline for (@typeInfo(Api).@"struct".fields) |f| {
        const p = std.c.dlsym(null, f.name.ptr) orelse {
            setErr("symbol {s} missing (WebKitGTK/GTK too old?)", .{f.name});
            return error.SymbolMissing;
        };
        @field(api, f.name) = @ptrCast(@alignCast(p));
    }
    S.done = true;
}

/// probe implements `rave-shell --probe`: one line on stdout, exit status by the caller.
pub fn probe() bool {
    load() catch {
        var b: [600]u8 = undefined;
        wire.writeLine(std.fmt.bufPrint(&b, "missing: {s}", .{loadError()}) catch "missing");
        return false;
    };
    // Surfaces are optional: a missing surface symbol is reported, never a failed probe.
    var sb: [200]u8 = undefined;
    const surf = if (linsurf.loadSurf()) "surfaces=gtk-memtex" else std.fmt.bufPrint(&sb, "surfaces=off(missing {s})", .{linsurf.missingSym()}) catch "surfaces=off";
    var b: [320]u8 = undefined;
    wire.writeLine(std.fmt.bufPrint(&b, "ok webkitgtk-6.0 {d}.{d}.{d} gtk {d}.{d}.{d} {s}", .{
        api.webkit_get_major_version(), api.webkit_get_minor_version(), api.webkit_get_micro_version(),
        api.gtk_get_major_version(),    api.gtk_get_minor_version(),    api.gtk_get_micro_version(),
        surf,
    }) catch "ok");
    return true;
}

/// surfacesAvailable: GTK/WebKit load AND every surface symbol resolves. main.zig injects the
/// surfaces runtime only then, so a box without them keeps [data-surface] as plain DOM.
pub fn surfacesAvailable() bool {
    load() catch return false;
    return linsurf.loadSurf();
}

// ── the window host ──────────────────────────────────────────────────────────

pub const Shell = struct {
    gpa: std.mem.Allocator,
    em: *wire.Emitter,

    title: []u8,
    init_w: i32,
    init_h: i32,
    start_hidden: bool,
    allow_gpu: bool,
    visual_hosting: bool, // Windows DirectComposition only; ignored here
    data_dir: []u8, // WebView2 profile dir on Windows; WebKit keeps its default per-user session
    boot_js: []u8,
    initial_html: []u8,
    close_detaches: bool = false,
    test_close: bool = false, // RAVE_MATE_WEBVIEW_TEST_MODE=close: close the window like a user, once
    test_pattern: bool = false, // RAVE_MATE_WEBVIEW_TEST_MODE=pattern: test-* surfaces get the generator
    overlay: ?*anyopaque = null, // GTK thread only; null = no surface layer (plain webview child)
    surf: ?*linsurf.Registry = null, // GTK thread only

    window: ?*anyopaque = null, // GTK thread only
    webview: ?*anyopaque = null, // GTK thread only
    loop: ?*anyopaque = null,
    alive: std.atomic.Value(bool) = .init(false), // window exists (postUi gate)
    streaming: std.atomic.Value(bool) = .init(false),

    init_mu: sync.Lock = .{},
    init_cond: sync.Cond = .{},
    init_state: u8 = 0, // 0 pending, 1 ok, 2 failed

    acts_mu: sync.Lock = .{},
    acts_cond: sync.Cond = .{},
    acts: std.ArrayList([]u8) = .empty, // cap 64, drop-on-full (cgoShell parity)
    acts_done: bool = false,

    gone: std.atomic.Value(bool) = .init(false),
};

/// One window per child process; GLib callbacks carry no Shell, so a global (winshell parity).
var g: ?*Shell = null;

const acts_cap = 64;
const beat_ms: c_uint = 2000; // procBeatInterval

/// start brings up the GTK thread and BLOCKS until the window exists or GTK failed (no display,
/// libraries missing): init then answers the daemon with the real outcome.
pub fn start(sh: *Shell) !void {
    load() catch {
        wire.errLine(loadError());
        return error.WebKitGtkMissing;
    };
    g = sh;
    _ = try std.Thread.spawn(.{}, gtkThread, .{sh});
    sh.init_mu.lock();
    while (sh.init_state == 0) sh.init_cond.wait(&sh.init_mu);
    const st = sh.init_state;
    sh.init_mu.unlock();
    if (st != 1) return error.DisplayUnavailable;
    _ = try std.Thread.spawn(.{}, actWorker, .{sh});
}

fn initDone(sh: *Shell, ok: bool) void {
    sh.init_mu.lock();
    sh.init_state = if (ok) 1 else 2;
    sh.init_cond.broadcast();
    sh.init_mu.unlock();
}

fn gtkThread(sh: *Shell) void {
    // app_id on Wayland / WM_CLASS on X11 = "rave-mate": matches rave-mate.desktop, so the
    // compositor shows the brand icon and groups the window with the launcher entry.
    api.g_set_prgname("rave-mate");
    api.g_set_application_name("rave-mate");
    if (api.gtk_init_check() == 0) {
        wire.errLine("rave-shell: gtk_init_check failed - no usable display (WAYLAND_DISPLAY/DISPLAY)");
        initDone(sh, false);
        return;
    }
    const win = api.gtk_window_new() orelse {
        initDone(sh, false);
        return;
    };
    const title: [:0]const u8 = sh.gpa.dupeZ(u8, sh.title) catch "rave-mate";
    api.gtk_window_set_title(win, title.ptr);
    api.gtk_window_set_icon_name(win, "rave-mate");
    // Logical px: GTK applies the monitor scale itself (DPI parity with winshell's per-monitor math).
    api.gtk_window_set_default_size(win, sh.init_w, sh.init_h);

    const wv = api.webkit_web_view_new() orelse {
        initDone(sh, false);
        return;
    };
    if (api.webkit_web_view_get_settings(wv)) |st| {
        api.webkit_settings_set_enable_developer_extras(st, 0);
        // GPU off by default (good-neighbour, WebView2 --disable-gpu parity); allowGpu opts in.
        api.webkit_settings_set_hardware_acceleration_policy(st, if (sh.allow_gpu) hw_accel_always else hw_accel_never);
    }
    const ucm = api.webkit_web_view_get_user_content_manager(wv);
    _ = api.webkit_user_content_manager_register_script_message_handler(ucm, "rave", null);
    _ = api.g_signal_connect_data(ucm, "script-message-received::rave", @ptrCast(&onScriptMessage), null, null, 0);
    // Document-start injection: binding shim + the DAEMON's runtimeJS bytes (never a local copy).
    if (sh.gpa.dupeZ(u8, sh.boot_js)) |js| {
        if (api.webkit_user_script_new(js.ptr, inject_top_frame, inject_at_document_start, null, null)) |us| {
            api.webkit_user_content_manager_add_script(ucm, us);
            api.webkit_user_script_unref(us);
        }
        sh.gpa.free(js);
    } else |_| {}
    _ = api.g_signal_connect_data(wv, "context-menu", @ptrCast(&onContextMenu), null, null, 0);
    _ = api.g_signal_connect_data(win, "close-request", @ptrCast(&onCloseRequest), null, null, 0);
    _ = api.g_signal_connect_data(win, "notify::is-active", @ptrCast(&onActiveChanged), null, null, 0);
    if (linsurf.build(sh.gpa, wv, sh.test_pattern)) |l| {
        api.gtk_window_set_child(win, l.overlay);
        sh.overlay = l.overlay;
        sh.surf = l.reg;
    } else {
        if (!linsurf.loadSurf()) {
            var eb: [200]u8 = undefined;
            wire.errLine(std.fmt.bufPrint(&eb, "rave-shell: native surfaces off - missing {s}", .{linsurf.missingSym()}) catch "rave-shell: native surfaces off");
        }
        api.gtk_window_set_child(win, wv);
    }

    sh.window = win;
    sh.webview = wv;
    sh.loop = api.g_main_loop_new(null, 0);
    loadHtml(sh, sh.initial_html);
    if (!sh.start_hidden) api.gtk_window_present(win);
    sh.alive.store(true, .release);
    sh.em.event("ready", .{ .hwnd = 0, .virtual = false });
    _ = api.g_timeout_add(beat_ms, onBeat, null);
    if (sh.test_close) _ = api.g_timeout_add(1500, onTestClose, null);
    initDone(sh, true);

    api.g_main_loop_run(sh.loop);
    sh.alive.store(false, .release);
    sh.gone.store(true, .seq_cst);
    sh.em.event("gone", wire.Empty{});
    std.c._exit(0); // loop over = the child is done (winshell ExitProcess(0) parity)
}

fn loadHtml(sh: *Shell, html: []const u8) void {
    const wv = sh.webview orelse return;
    const z = sh.gpa.dupeZ(u8, html) catch return;
    defer sh.gpa.free(z);
    api.webkit_web_view_load_html(wv, z.ptr, null);
}

fn execScript(sh: *Shell, js: []const u8) void {
    const wv = sh.webview orelse return;
    api.webkit_web_view_evaluate_javascript(wv, js.ptr, @intCast(js.len), null, null, null, null, null);
}

// ── GTK-thread mailbox ──

pub const UiMsg = union(enum) {
    doc: []u8,
    eval_js: []u8,
    resize: struct { w: i32, h: i32 },
    show: bool, // activate: user-initiated only
    surface_test: bool,
    shot: *ShotReq,
    quit,
};

/// ShotReq is one screenshot request; surf = crop to the surface presenting frames (w = -1 sentinel).
pub const ShotReq = struct { rid: []u8, path: []u8, x: i32, y: i32, w: i32, h: i32, surf: bool };

/// postUi hands one message to the GTK thread (g_idle_add: thread-safe, FIFO at equal priority).
/// Pre-window / post-close frames are DROPPED - winshell parity; the daemon re-pushes on ready.
pub fn postUi(sh: *Shell, m: UiMsg) void {
    if (!sh.alive.load(.acquire) and m != .quit) {
        freeUiMsg(sh, m);
        return;
    }
    const boxed = sh.gpa.create(UiMsg) catch {
        freeUiMsg(sh, m);
        return;
    };
    boxed.* = m;
    _ = api.g_idle_add(onUiMsg, boxed);
}

fn freeUiMsg(sh: *Shell, m: UiMsg) void {
    switch (m) {
        .doc, .eval_js => |s| sh.gpa.free(s),
        .shot => |r| freeShot(sh, r),
        else => {},
    }
}

fn onUiMsg(data: ?*anyopaque) callconv(.c) gboolean {
    const sh = g orelse return 0;
    const boxed: *UiMsg = @ptrCast(@alignCast(data orelse return 0));
    defer sh.gpa.destroy(boxed);
    defer freeUiMsg(sh, boxed.*);
    const win = sh.window;
    switch (boxed.*) {
        .doc => |html| loadHtml(sh, html),
        .eval_js => |js| execScript(sh, js),
        .resize => |r| if (win) |w| api.gtk_window_set_default_size(w, r.w, r.h),
        .show => |activate| if (win) |w| {
            // present = map + raise + request activation (consumes XDG_ACTIVATION_TOKEN on
            // Wayland); a background show only maps - the compositor's focus policy decides.
            if (activate) api.gtk_window_present(w) else api.gtk_widget_set_visible(w, 1);
        },
        .surface_test => |on| execScript(sh, if (on) "window.__sfTest&&window.__sfTest(true);" else "window.__sfTest&&window.__sfTest(false);"),
        .shot => |r| {
            boxed.* = .quit; // ownership moves to shotHere; the deferred free (evaluated at exit) is a no-op
            shotHere(sh, r);
            return 0;
        },
        .quit => {
            if (win) |w| {
                sh.window = null;
                sh.webview = null;
                sh.alive.store(false, .release);
                api.gtk_window_destroy(w);
            }
            api.g_main_loop_quit(sh.loop);
        },
    }
    return 0; // G_SOURCE_REMOVE
}

// ── GTK signal handlers (GTK thread) ──

fn onCloseRequest(win: ?*anyopaque, _: ?*anyopaque) callconv(.c) gboolean {
    const sh = g orelse return 0;
    if (sh.close_detaches) {
        // Attach mode: the window ends; the daemon stops this child on `closed` (procShell.detach).
        sh.alive.store(false, .release);
        sh.window = null;
        sh.webview = null;
        sh.em.event("closed", wire.Empty{});
        return 0; // default handler destroys the window
    }
    api.gtk_widget_set_visible(win, 0); // close-to-tray parity: hide, never quit
    sh.em.event("win", .{ .focused = false, .minimized = false, .sizeMove = false, .hidden = true });
    return 1;
}

fn onActiveChanged(win: ?*anyopaque, _: ?*anyopaque, _: ?*anyopaque) callconv(.c) void {
    const sh = g orelse return;
    const active = api.gtk_window_is_active(win) != 0;
    sh.em.event("win", .{ .focused = active, .minimized = false, .sizeMove = false, .hidden = false });
}

fn onContextMenu(_: ?*anyopaque, _: ?*anyopaque, _: ?*anyopaque, _: ?*anyopaque) callconv(.c) gboolean {
    return 1; // no default context menu (WebView2 AreDefaultContextMenusEnabled=0 parity)
}

/// onTestClose: gtk_window_close emits close-request exactly like the title-bar X (test mode only).
fn onTestClose(_: ?*anyopaque) callconv(.c) gboolean {
    const sh = g orelse return 0;
    if (sh.window) |w| api.gtk_window_close(w);
    return 0;
}

fn onBeat(_: ?*anyopaque) callconv(.c) gboolean {
    const sh = g orelse return 0;
    if (!sh.alive.load(.acquire)) return 0; // window closed: stop beating (the daemon is stopping us)
    // Dispatched on the GTK thread; the page routes it back via the binding shim, so a wedged
    // webview stops beating and the daemon Host restarts the child.
    execScript(sh, "window.__rave_evalResult(\"__beat\",'1');");
    return 1; // G_SOURCE_CONTINUE
}

fn onScriptMessage(_: ?*anyopaque, value: ?*anyopaque, _: ?*anyopaque) callconv(.c) void {
    const sh = g orelse return;
    const raw = api.jsc_value_to_string(value) orelse return;
    defer api.g_free(raw);
    var arena_state: std.heap.ArenaAllocator = .init(sh.gpa);
    defer arena_state.deinit();
    switch (pageMsg(arena_state.allocator(), std.mem.span(raw))) {
        .act => |p| postAct(sh, p),
        .beat => sh.em.event("heartbeat", wire.Empty{}),
        .eval_result => |r| sh.em.event("evalres", .{ .id = r.id, .result = r.result }),
        .surfaces => |text| if (sh.surf) |reg| {
            // Script messages land on the GTK thread: apply inline, no hop (R4: no lag vs the DOM).
            var buf: [surfreport.cap]surfreport.Report = undefined;
            if (surfreport.parse(arena_state.allocator(), text, &buf)) |p| reg.apply(buf[0..p.n], p.dropped);
        },
        .ignore => {},
    }
}

/// PageMsg is one binding-shim message ({"m":"a"|"r"|"s",...}) classified.
pub const PageMsg = union(enum) {
    act: []const u8,
    beat,
    eval_result: struct { id: []const u8, result: []const u8 },
    surfaces: []const u8, // surfaces report ("s"): the raw message, parsed by surfreport
    ignore, // malformed / unknown
};

/// pageMsg classifies a shim message (pure; winshell msgInvoke parity).
pub fn pageMsg(arena: std.mem.Allocator, text: []const u8) PageMsg {
    const Bind = struct {
        m: []const u8 = "",
        p: []const u8 = "",
        i: []const u8 = "",
        r: []const u8 = "",
    };
    const b = std.json.parseFromSliceLeaky(Bind, arena, text, .{ .ignore_unknown_fields = true }) catch return .ignore;
    if (std.mem.eql(u8, b.m, "a")) return .{ .act = b.p };
    if (std.mem.eql(u8, b.m, "r")) {
        if (std.mem.eql(u8, b.i, "__beat")) return .beat;
        return .{ .eval_result = .{ .id = b.i, .result = b.r } };
    }
    if (std.mem.eql(u8, b.m, "s")) return .{ .surfaces = text };
    return .ignore;
}

// ── act worker (winshell parity) ──

/// postAct enqueues a payload on the serial act worker. Queue full = drop, never block.
pub fn postAct(sh: *Shell, payload: []const u8) void {
    const copy = sh.gpa.dupe(u8, payload) catch return;
    sh.acts_mu.lock();
    defer sh.acts_mu.unlock();
    if (sh.acts_done or sh.acts.items.len >= acts_cap) {
        sh.gpa.free(copy);
        return;
    }
    sh.acts.append(sh.gpa, copy) catch {
        sh.gpa.free(copy);
        return;
    };
    sh.acts_cond.signal();
}

fn actWorker(sh: *Shell) void {
    while (true) {
        sh.acts_mu.lock();
        while (sh.acts.items.len == 0 and !sh.acts_done) sh.acts_cond.wait(&sh.acts_mu);
        if (sh.acts_done and sh.acts.items.len == 0) {
            sh.acts_mu.unlock();
            return;
        }
        const p = sh.acts.orderedRemove(0);
        sh.acts_mu.unlock();
        sh.em.event("action", .{ .payload = p });
        sh.gpa.free(p);
    }
}

// ── surfaces + screenshots ──

/// surfaceTest injects/removes the page's own test hole (surfaces.js __sfTest): a solid colour, or
/// the generator's frames under RAVE_MATE_WEBVIEW_TEST_MODE=pattern.
pub fn surfaceTest(sh: *Shell, on: bool) void {
    postUi(sh, .{ .surface_test = on });
}

/// surfaceShot captures ONLY the visible rect of the surface presenting producer frames.
pub fn surfaceShot(sh: *Shell, rid: []const u8, path: []const u8) void {
    postShot(sh, rid, path, 0, 0, 0, 0, true);
}

/// capture: client-area screenshot (device px; w<=0||h<=0 = whole) → PNG at path. Rendered on the
/// GTK thread, encoded + written on its own thread; pixels never cross the pipe.
pub fn capture(sh: *Shell, rid: []const u8, path: []const u8, x: i32, y: i32, w: i32, h: i32) void {
    postShot(sh, rid, path, x, y, w, h, false);
}

fn postShot(sh: *Shell, rid: []const u8, path: []const u8, x: i32, y: i32, w: i32, h: i32, surf: bool) void {
    if (!sh.alive.load(.acquire)) {
        sh.em.event("shotres", .{ .rid = rid, .err = "no window" });
        return;
    }
    const r = sh.gpa.create(ShotReq) catch return;
    const rid_c = sh.gpa.dupe(u8, rid) catch {
        sh.gpa.destroy(r);
        return;
    };
    const path_c = sh.gpa.dupe(u8, path) catch {
        sh.gpa.free(rid_c);
        sh.gpa.destroy(r);
        return;
    };
    r.* = .{ .rid = rid_c, .path = path_c, .x = x, .y = y, .w = w, .h = h, .surf = surf };
    postUi(sh, .{ .shot = r });
}

fn freeShot(sh: *Shell, r: *ShotReq) void {
    sh.gpa.free(r.rid);
    sh.gpa.free(r.path);
    sh.gpa.destroy(r);
}

/// shotHere (GTK thread) renders the composited window, then hands the pixels to an encoder
/// thread. Owns r.
fn shotHere(sh: *Shell, r: *ShotReq) void {
    const ov = sh.overlay orelse {
        sh.em.event("shotres", .{ .rid = r.rid, .err = "screenshot needs the surface layer (GTK/WebKit symbol missing)" });
        freeShot(sh, r);
        return;
    };
    if (r.surf) {
        const reg = sh.surf.?;
        reg.logSources();
        const pr = reg.producerRect() orelse {
            sh.em.event("shotres", .{ .rid = r.rid, .err = "no surface is presenting producer frames" });
            freeShot(sh, r);
            return;
        };
        r.x = @intCast(pr[0]);
        r.y = @intCast(pr[1]);
        r.w = @intCast(pr[2]);
        r.h = @intCast(pr[3]);
    }
    const shot = linsurf.snapshot(sh.gpa, ov) catch {
        sh.em.event("shotres", .{ .rid = r.rid, .err = "window render failed" });
        freeShot(sh, r);
        return;
    };
    const Job = struct {
        fn run(s: *Shell, req: *ShotReq, img: linsurf.Shot) void {
            defer s.gpa.free(img.px);
            defer freeShot(s, req);
            const enc = linsurf.encodeCrop(s.gpa, img, req.x, req.y, req.w, req.h) catch |e| {
                s.em.event("shotres", .{ .rid = req.rid, .err = if (e == error.EmptyRegion) "empty capture region" else "png encode failed" });
                return;
            };
            defer s.gpa.free(enc);
            if (linsurf.writeFile(s.gpa, req.path, enc)) |msg| {
                s.em.event("shotres", .{ .rid = req.rid, .err = msg });
            } else {
                s.em.event("shotres", .{ .rid = req.rid });
            }
        }
    };
    _ = std.Thread.spawn(.{}, Job.run, .{ sh, r, shot }) catch {
        sh.em.event("shotres", .{ .rid = r.rid, .err = "no encoder thread" });
        sh.gpa.free(shot.px);
        freeShot(sh, r);
    };
}

/// setStreaming records the governor signal (no process-priority change on Linux yet).
pub fn setStreaming(sh: *Shell, on: bool) void {
    sh.streaming.store(on, .seq_cst);
}

/// terminate asks the GTK thread to close + quit its loop; hard-exits after grace_ms if it has not
/// unwound (childForceExitGrace parity).
pub fn terminate(sh: *Shell, grace_ms: u32) void {
    if (sh.loop == null) {
        sh.em.event("gone", wire.Empty{});
        std.c._exit(0);
    }
    postUi(sh, .quit);
    _ = std.Thread.spawn(.{}, forceExit, .{ sh, grace_ms }) catch {};
}

fn forceExit(sh: *Shell, grace_ms: u32) void {
    var waited: u32 = 0;
    while (waited < grace_ms) : (waited += 25) {
        if (sh.gone.load(.seq_cst)) return;
        sync.sleepMs(25);
    }
    wire.errLine("rave-shell: window did not unwind in grace - hard exit");
    sh.em.event("gone", wire.Empty{});
    std.c._exit(0);
}

test "pageMsg classifies shim messages" {
    var arena_state: std.heap.ArenaAllocator = .init(std.testing.allocator);
    defer arena_state.deinit();
    const a = arena_state.allocator();
    try std.testing.expectEqualStrings("{\"act\":\"tab\"}", pageMsg(a, "{\"m\":\"a\",\"p\":\"{\\\"act\\\":\\\"tab\\\"}\"}").act);
    try std.testing.expect(pageMsg(a, "{\"m\":\"r\",\"i\":\"__beat\",\"r\":\"1\"}") == .beat);
    const r = pageMsg(a, "{\"m\":\"r\",\"i\":\"e7\",\"r\":\"ok\"}").eval_result;
    try std.testing.expectEqualStrings("e7", r.id);
    try std.testing.expectEqualStrings("ok", r.result);
    try std.testing.expect(pageMsg(a, "{\"m\":\"s\",\"v\":[],\"d\":0}") == .surfaces);
    try std.testing.expect(pageMsg(a, "not json") == .ignore);
}

test "Api field names are the C symbols the probe resolves" {
    inline for (@typeInfo(Api).@"struct".fields) |f| {
        try std.testing.expect(std.mem.startsWith(u8, f.name, "g_") or std.mem.startsWith(u8, f.name, "gtk_") or
            std.mem.startsWith(u8, f.name, "jsc_") or std.mem.startsWith(u8, f.name, "webkit_"));
    }
    try std.testing.expectEqualStrings("libwebkitgtk-6.0.so.4", libs[libs.len - 1]);
}

test {
    _ = linsurf;
}
