//! Linux tray host: `rave-shell --tray [icon.argb]`. A StatusNotifierItem (KDE/freedesktop tray
//! protocol) + com.canonical.dbusmenu over the session bus, GIO GDBus dlopen'ed (glib/gobject/gio
//! only - no GTK, no WebKit, no display: a box that cannot host a window still gets a tray).
//!
//! Pure VIEW + INPUT TRANSPORT, like the window child: the daemon owns the menu model and every
//! action. stdin (newline JSON): {"tip":"...","items":[{id,parent,label,sep,toggle,disabled}]}
//! replaces the whole menu (toggle: 0 none, 1 unchecked, 2 checked; parent 0 = top level).
//! stdout lines: `registered` (a tray host took the item), `activate` (left click), `click <id>`,
//! `about` (menu about to open: the daemon may push a fresh model), `error <why>`.
//! stdin EOF/HUP = daemon gone -> exit 0.
//!
//! One thread: GLib main loop; stdin is a g_unix_fd_add source. Bounded: line <= 64 KiB (oversize
//! is dropped), items <= 256, labels <= 200 bytes, reply text <= 96 KiB.

const std = @import("std");

const gboolean = c_int;

extern "c" fn read(fd: c_int, buf: [*]u8, n: usize) isize;
extern "c" fn write(fd: c_int, buf: [*]const u8, n: usize) isize;
extern "c" fn open(path: [*:0]const u8, flags: c_int, ...) c_int;
extern "c" fn close(fd: c_int) c_int;
extern "c" fn _exit(code: c_int) noreturn;

pub const libs = [_][:0]const u8{ "libglib-2.0.so.0", "libgobject-2.0.so.0", "libgio-2.0.so.0" };

const MethodCall = *const fn (?*anyopaque, ?[*:0]const u8, ?[*:0]const u8, ?[*:0]const u8, ?[*:0]const u8, ?*anyopaque, ?*anyopaque, ?*anyopaque) callconv(.c) void;
const GetProp = *const fn (?*anyopaque, ?[*:0]const u8, ?[*:0]const u8, ?[*:0]const u8, ?[*:0]const u8, ?*?*anyopaque, ?*anyopaque) callconv(.c) ?*anyopaque;
const NameAppeared = *const fn (?*anyopaque, ?[*:0]const u8, ?[*:0]const u8, ?*anyopaque) callconv(.c) void;
const NameVanished = *const fn (?*anyopaque, ?[*:0]const u8, ?*anyopaque) callconv(.c) void;
const FdFunc = *const fn (c_int, c_uint, ?*anyopaque) callconv(.c) gboolean;

/// GDBusInterfaceVTable (gio/gdbusconnection.h): three callbacks + 8 reserved pointers.
const VTable = extern struct {
    method_call: ?MethodCall,
    get_property: ?GetProp,
    set_property: ?*anyopaque = null,
    padding: [8]?*anyopaque = @splat(null),
};

/// Api: field name == C symbol name.
const Api = struct {
    g_main_loop_new: *const fn (?*anyopaque, gboolean) callconv(.c) ?*anyopaque,
    g_main_loop_run: *const fn (?*anyopaque) callconv(.c) void,
    g_unix_fd_add: *const fn (c_int, c_uint, FdFunc, ?*anyopaque) callconv(.c) c_uint,
    g_variant_parse: *const fn (?[*:0]const u8, [*]const u8, ?[*]const u8, ?*?[*]const u8, ?*?*anyopaque) callconv(.c) ?*anyopaque,
    g_variant_unref: *const fn (?*anyopaque) callconv(.c) void,
    g_variant_get_child_value: *const fn (?*anyopaque, usize) callconv(.c) ?*anyopaque,
    g_variant_n_children: *const fn (?*anyopaque) callconv(.c) usize,
    g_variant_get_int32: *const fn (?*anyopaque) callconv(.c) i32,
    g_variant_get_string: *const fn (?*anyopaque, ?*usize) callconv(.c) [*:0]const u8,
    g_variant_new_fixed_array: *const fn ([*:0]const u8, ?*const anyopaque, usize, usize) callconv(.c) ?*anyopaque,
    g_variant_new_int32: *const fn (i32) callconv(.c) ?*anyopaque,
    g_variant_new_tuple: *const fn ([*]const ?*anyopaque, usize) callconv(.c) ?*anyopaque,
    g_variant_new_array: *const fn (?[*:0]const u8, ?[*]const ?*anyopaque, usize) callconv(.c) ?*anyopaque,
    g_error_free: *const fn (?*anyopaque) callconv(.c) void,
    g_bus_get_sync: *const fn (c_int, ?*anyopaque, ?*?*anyopaque) callconv(.c) ?*anyopaque,
    g_dbus_connection_get_unique_name: *const fn (?*anyopaque) callconv(.c) ?[*:0]const u8,
    g_dbus_node_info_new_for_xml: *const fn ([*:0]const u8, ?*?*anyopaque) callconv(.c) ?*anyopaque,
    g_dbus_node_info_lookup_interface: *const fn (?*anyopaque, [*:0]const u8) callconv(.c) ?*anyopaque,
    g_dbus_connection_register_object: *const fn (?*anyopaque, [*:0]const u8, ?*anyopaque, *const VTable, ?*anyopaque, ?*anyopaque, ?*?*anyopaque) callconv(.c) c_uint,
    g_dbus_connection_call: *const fn (?*anyopaque, ?[*:0]const u8, [*:0]const u8, [*:0]const u8, [*:0]const u8, ?*anyopaque, ?[*:0]const u8, c_int, c_int, ?*anyopaque, ?*anyopaque, ?*anyopaque) callconv(.c) void,
    g_dbus_connection_emit_signal: *const fn (?*anyopaque, ?[*:0]const u8, [*:0]const u8, [*:0]const u8, [*:0]const u8, ?*anyopaque, ?*?*anyopaque) callconv(.c) gboolean,
    g_dbus_method_invocation_return_value: *const fn (?*anyopaque, ?*anyopaque) callconv(.c) void,
    g_bus_watch_name_on_connection: *const fn (?*anyopaque, [*:0]const u8, c_int, ?NameAppeared, ?NameVanished, ?*anyopaque, ?*anyopaque) callconv(.c) c_uint,
};

var api: Api = undefined;

fn load() ?[]const u8 {
    for (libs) |name| {
        if (std.c.dlopen(name.ptr, .{ .NOW = true, .GLOBAL = true }) == null) return name;
    }
    inline for (@typeInfo(Api).@"struct".fields) |f| {
        const p = std.c.dlsym(null, f.name.ptr) orelse return f.name;
        @field(api, f.name) = @ptrCast(@alignCast(p));
    }
    return null;
}

// ── wire out ─────────────────────────────────────────────────────────────────

fn out(comptime fmt: []const u8, args: anytype) void {
    var b: [400]u8 = undefined;
    const s = std.fmt.bufPrint(&b, fmt ++ "\n", args) catch return;
    _ = write(1, s.ptr, s.len);
}

// ── menu model ───────────────────────────────────────────────────────────────

pub const max_items = 256;
pub const max_label = 200;

pub const Item = struct {
    id: i32 = 0,
    parent: i32 = 0,
    label: []const u8 = "",
    sep: bool = false,
    toggle: u8 = 0, // 0 none, 1 unchecked, 2 checked
    disabled: bool = false,
};

const Model = struct {
    tip: []const u8 = "rave-mate",
    items: []const Item = &.{},
};

var model_arena: ?std.heap.ArenaAllocator = null;
var model: Model = .{};
var revision: u32 = 1;

var conn: ?*anyopaque = null;
var icon: []const u8 = &.{}; // ARGB32 big-endian, icon_w*icon_h*4
var icon_w: i32 = 0;
var icon_h: i32 = 0;

const sni_path = "/StatusNotifierItem";
const sni_iface = "org.kde.StatusNotifierItem";
const menu_path = "/MenuBar";
const menu_iface = "com.canonical.dbusmenu";
const watcher = "org.kde.StatusNotifierWatcher";

const introspection =
    \\<node>
    \\ <interface name="org.kde.StatusNotifierItem">
    \\  <property name="Category" type="s" access="read"/>
    \\  <property name="Id" type="s" access="read"/>
    \\  <property name="Title" type="s" access="read"/>
    \\  <property name="Status" type="s" access="read"/>
    \\  <property name="WindowId" type="u" access="read"/>
    \\  <property name="IconName" type="s" access="read"/>
    \\  <property name="IconPixmap" type="a(iiay)" access="read"/>
    \\  <property name="OverlayIconName" type="s" access="read"/>
    \\  <property name="AttentionIconName" type="s" access="read"/>
    \\  <property name="ToolTip" type="(sa(iiay)ss)" access="read"/>
    \\  <property name="ItemIsMenu" type="b" access="read"/>
    \\  <property name="Menu" type="o" access="read"/>
    \\  <method name="ContextMenu"><arg type="i" direction="in"/><arg type="i" direction="in"/></method>
    \\  <method name="Activate"><arg type="i" direction="in"/><arg type="i" direction="in"/></method>
    \\  <method name="SecondaryActivate"><arg type="i" direction="in"/><arg type="i" direction="in"/></method>
    \\  <method name="Scroll"><arg type="i" direction="in"/><arg type="s" direction="in"/></method>
    \\  <signal name="NewTitle"/><signal name="NewIcon"/><signal name="NewToolTip"/>
    \\  <signal name="NewStatus"><arg type="s"/></signal>
    \\ </interface>
    \\ <interface name="com.canonical.dbusmenu">
    \\  <property name="Version" type="u" access="read"/>
    \\  <property name="TextDirection" type="s" access="read"/>
    \\  <property name="Status" type="s" access="read"/>
    \\  <property name="IconThemePath" type="as" access="read"/>
    \\  <method name="GetLayout"><arg type="i" direction="in"/><arg type="i" direction="in"/><arg type="as" direction="in"/><arg type="u" direction="out"/><arg type="(ia{sv}av)" direction="out"/></method>
    \\  <method name="GetGroupProperties"><arg type="ai" direction="in"/><arg type="as" direction="in"/><arg type="a(ia{sv})" direction="out"/></method>
    \\  <method name="GetProperty"><arg type="i" direction="in"/><arg type="s" direction="in"/><arg type="v" direction="out"/></method>
    \\  <method name="Event"><arg type="i" direction="in"/><arg type="s" direction="in"/><arg type="v" direction="in"/><arg type="u" direction="in"/></method>
    \\  <method name="EventGroup"><arg type="a(isvu)" direction="in"/><arg type="ai" direction="out"/></method>
    \\  <method name="AboutToShow"><arg type="i" direction="in"/><arg type="b" direction="out"/></method>
    \\  <method name="AboutToShowGroup"><arg type="ai" direction="in"/><arg type="ai" direction="out"/><arg type="ai" direction="out"/></method>
    \\  <signal name="ItemsPropertiesUpdated"><arg type="a(ia{sv})"/><arg type="a(ias)"/></signal>
    \\  <signal name="LayoutUpdated"><arg type="u"/><arg type="i"/></signal>
    \\  <signal name="ItemActivationRequested"><arg type="i"/><arg type="u"/></signal>
    \\ </interface>
    \\</node>
;

// ── GVariant text builder (g_variant_parse input; fixed buffer, overflow = truncated flag) ────

pub const Text = struct {
    buf: []u8,
    len: usize = 0,
    overflow: bool = false,

    pub fn add(t: *Text, s: []const u8) void {
        if (t.len + s.len + 1 > t.buf.len) {
            t.overflow = true;
            return;
        }
        @memcpy(t.buf[t.len..][0..s.len], s);
        t.len += s.len;
    }

    pub fn int(t: *Text, v: i64) void {
        var b: [24]u8 = undefined;
        t.add(std.fmt.bufPrint(&b, "{d}", .{v}) catch "0");
    }

    /// str appends s as a GVariant text string literal ('...'): quote, backslash and control
    /// bytes escaped; UTF-8 passes through (labels arrive as JSON, i.e. valid UTF-8).
    pub fn str(t: *Text, s: []const u8) void {
        t.add("'");
        for (s[0..@min(s.len, max_label)]) |ch| {
            switch (ch) {
                '\'' => t.add("\\'"),
                '\\' => t.add("\\\\"),
                '\n' => t.add(" "),
                0...9, 11...31, 127 => {},
                else => t.add(&[_]u8{ch}),
            }
        }
        t.add("'");
    }

    pub fn z(t: *Text) ?[*:0]const u8 {
        if (t.overflow) return null;
        t.buf[t.len] = 0;
        return @ptrCast(t.buf.ptr);
    }
};

fn props(t: *Text, it: Item) void {
    if (it.sep) {
        t.add("{'type': <'separator'>}");
        return;
    }
    t.add("{'label': <");
    t.str(it.label);
    t.add(">");
    if (it.disabled) t.add(", 'enabled': <false>");
    if (it.toggle != 0) {
        t.add(", 'toggle-type': <'checkmark'>, 'toggle-state': <int32 ");
        t.int(if (it.toggle == 2) 1 else 0);
        t.add(">");
    }
    if (hasChildren(it.id)) t.add(", 'children-display': <'submenu'>");
    t.add("}");
}

fn hasChildren(id: i32) bool {
    for (model.items) |c| if (c.parent == id) return true;
    return false;
}

/// children appends the av of parent's children (depth-bounded: a malformed parent cycle cannot recurse).
fn children(t: *Text, parent: i32, depth: u8) void {
    var n: usize = 0;
    if (depth < 4) {
        for (model.items) |it| {
            if (it.parent != parent or it.id == parent) continue;
            t.add(if (n == 0) "[" else ", ");
            n += 1;
            t.add("<(int32 ");
            t.int(it.id);
            t.add(", ");
            props(t, it);
            t.add(", ");
            children(t, it.id, depth + 1);
            t.add(")>");
        }
    }
    t.add(if (n == 0) "@av []" else "]");
}

/// layoutText renders GetLayout's reply "(u(ia{sv}av))" for the subtree under parent.
pub fn layoutText(t: *Text, parent: i32) void {
    t.add("(uint32 ");
    t.int(revision);
    t.add(", (int32 ");
    t.int(parent);
    t.add(", {'children-display': <'submenu'>}, ");
    children(t, parent, 0);
    t.add("))");
}

/// groupText renders GetGroupProperties' reply "(a(ia{sv}))" for every item.
pub fn groupText(t: *Text) void {
    if (model.items.len == 0) {
        t.add("(@a(ia{sv}) [],)");
        return;
    }
    t.add("([");
    for (model.items, 0..) |it, i| {
        if (i > 0) t.add(", ");
        t.add("(int32 ");
        t.int(it.id);
        t.add(", ");
        props(t, it);
        t.add(")");
    }
    t.add("],)");
}

var text_buf: [96 * 1024]u8 = undefined;

fn parsed(t: *Text, ty: ?[*:0]const u8) ?*anyopaque {
    const z = t.z() orelse return null;
    var err: ?*anyopaque = null;
    const v = api.g_variant_parse(ty, @ptrCast(z), null, null, &err);
    if (err) |e| api.g_error_free(e);
    return v;
}

fn lit(ty: ?[*:0]const u8, s: []const u8) ?*anyopaque {
    var b: [1200]u8 = undefined;
    var t: Text = .{ .buf = &b };
    t.add(s);
    return parsed(&t, ty);
}

/// reply answers inv with v (a full reference from g_variant_parse; null = empty reply).
fn reply(inv: ?*anyopaque, v: ?*anyopaque) void {
    api.g_dbus_method_invocation_return_value(inv, v);
    if (v) |p| api.g_variant_unref(p);
}

fn eq(a: ?[*:0]const u8, b: []const u8) bool {
    return if (a) |p| std.mem.eql(u8, std.mem.span(p), b) else false;
}

// ── D-Bus callbacks (main loop thread) ───────────────────────────────────────

fn childI32(v: ?*anyopaque, i: usize) i32 {
    const c = api.g_variant_get_child_value(v, i);
    defer api.g_variant_unref(c);
    return api.g_variant_get_int32(c);
}

fn eventOf(ev: ?*anyopaque) void {
    const id = childI32(ev, 0);
    const name = api.g_variant_get_child_value(ev, 1);
    defer api.g_variant_unref(name);
    if (std.mem.eql(u8, std.mem.span(api.g_variant_get_string(name, null)), "clicked")) out("click {d}", .{id});
}

fn onMethod(_: ?*anyopaque, _: ?[*:0]const u8, _: ?[*:0]const u8, iface: ?[*:0]const u8, method: ?[*:0]const u8, params: ?*anyopaque, inv: ?*anyopaque, _: ?*anyopaque) callconv(.c) void {
    if (eq(iface, sni_iface)) {
        if (eq(method, "Activate")) out("activate", .{});
        return reply(inv, null);
    }
    var t: Text = .{ .buf = &text_buf };
    if (eq(method, "GetLayout")) {
        layoutText(&t, childI32(params, 0));
        return reply(inv, parsed(&t, "(u(ia{sv}av))") orelse lit("(u(ia{sv}av))", "(uint32 0, (int32 0, @a{sv} {}, @av []))"));
    }
    if (eq(method, "GetGroupProperties")) {
        groupText(&t);
        return reply(inv, parsed(&t, "(a(ia{sv}))") orelse lit(null, "(@a(ia{sv}) [],)"));
    }
    if (eq(method, "GetProperty")) return reply(inv, lit(null, "(<''>,)"));
    if (eq(method, "Event")) {
        eventOf(params);
        return reply(inv, null);
    }
    if (eq(method, "EventGroup")) {
        const arr = api.g_variant_get_child_value(params, 0);
        defer api.g_variant_unref(arr);
        var i: usize = 0;
        const n = api.g_variant_n_children(arr);
        while (i < n and i < 64) : (i += 1) {
            const ev = api.g_variant_get_child_value(arr, i);
            defer api.g_variant_unref(ev);
            eventOf(ev);
        }
        return reply(inv, lit(null, "(@ai [],)"));
    }
    if (eq(method, "AboutToShow")) {
        out("about", .{});
        return reply(inv, lit(null, "(false,)"));
    }
    if (eq(method, "AboutToShowGroup")) return reply(inv, lit(null, "(@ai [], @ai [])"));
    reply(inv, null);
}

/// pixmap builds a(iiay) with the one icon (floating; GDBus sinks it), or an empty array.
fn pixmap() ?*anyopaque {
    if (icon.len == 0) return lit("a(iiay)", "[]");
    const tup = [_]?*anyopaque{
        api.g_variant_new_int32(icon_w),
        api.g_variant_new_int32(icon_h),
        api.g_variant_new_fixed_array("y", icon.ptr, icon.len, 1),
    };
    const one = [_]?*anyopaque{api.g_variant_new_tuple(&tup, tup.len)};
    return api.g_variant_new_array("(iiay)", &one, one.len);
}

fn onGetProp(_: ?*anyopaque, _: ?[*:0]const u8, _: ?[*:0]const u8, iface: ?[*:0]const u8, prop: ?[*:0]const u8, _: ?*?*anyopaque, _: ?*anyopaque) callconv(.c) ?*anyopaque {
    if (eq(iface, menu_iface)) {
        if (eq(prop, "Version")) return lit(null, "uint32 3");
        if (eq(prop, "TextDirection")) return lit(null, "'ltr'");
        if (eq(prop, "Status")) return lit(null, "'normal'");
        return lit(null, "@as []");
    }
    if (eq(prop, "Category")) return lit(null, "'ApplicationStatus'");
    if (eq(prop, "Id") or eq(prop, "Title")) return lit(null, "'rave-mate'");
    if (eq(prop, "Status")) return lit(null, "'Active'");
    if (eq(prop, "WindowId")) return lit(null, "uint32 0");
    // The pixmap is the icon when there is one: a theme name the host cannot resolve would win
    // over it and render a blank slot.
    if (eq(prop, "IconName")) return lit(null, if (icon.len == 0) "'rave-mate'" else "''");
    if (eq(prop, "IconPixmap")) return pixmap();
    if (eq(prop, "ItemIsMenu")) return lit(null, "false");
    if (eq(prop, "Menu")) return lit(null, "objectpath '" ++ menu_path ++ "'");
    if (eq(prop, "ToolTip")) {
        var b: [600]u8 = undefined;
        var t: Text = .{ .buf = &b };
        t.add("('', @a(iiay) [], ");
        t.str(model.tip);
        t.add(", '')");
        return parsed(&t, "(sa(iiay)ss)");
    }
    return lit(null, "''");
}

const vtable: VTable = .{ .method_call = onMethod, .get_property = onGetProp };

fn onWatcher(c: ?*anyopaque, _: ?[*:0]const u8, _: ?[*:0]const u8, _: ?*anyopaque) callconv(.c) void {
    const me = api.g_dbus_connection_get_unique_name(c) orelse return;
    var b: [300]u8 = undefined;
    var t: Text = .{ .buf = &b };
    t.add("(");
    t.str(std.mem.span(me));
    t.add(",)");
    const arg = parsed(&t, "(s)") orelse return;
    api.g_dbus_connection_call(c, watcher, "/StatusNotifierWatcher", watcher, "RegisterStatusNotifierItem", arg, null, 0, -1, null, null, null);
    api.g_variant_unref(arg);
    out("registered", .{});
}

fn onWatcherGone(_: ?*anyopaque, _: ?[*:0]const u8, _: ?*anyopaque) callconv(.c) void {
    out("unregistered", .{});
}

fn signal(path: [*:0]const u8, iface: [*:0]const u8, name: [*:0]const u8, v: ?*anyopaque) void {
    _ = api.g_dbus_connection_emit_signal(conn, null, path, iface, name, v, null);
    if (v) |p| api.g_variant_unref(p);
}

// ── stdin (main loop source) ─────────────────────────────────────────────────

const max_line = 64 * 1024;
var line_buf: [max_line]u8 = undefined;
var line_len: usize = 0;
var line_skip = false; // oversize line: drop through its newline

/// setModel replaces the menu from one JSON line. false = malformed (kept the old model).
pub fn setModel(gpa: std.mem.Allocator, json: []const u8) bool {
    var arena: std.heap.ArenaAllocator = .init(gpa);
    const m = std.json.parseFromSliceLeaky(Model, arena.allocator(), json, .{ .ignore_unknown_fields = true }) catch {
        arena.deinit();
        return false;
    };
    if (m.items.len > max_items) {
        arena.deinit();
        return false;
    }
    if (model_arena) |*old| old.deinit();
    model_arena = arena;
    model = m;
    revision +%= 1;
    return true;
}

var g_gpa: std.mem.Allocator = undefined;

fn onLine(line: []const u8) void {
    const s = std.mem.trim(u8, line, " \t\r");
    if (s.len == 0) return;
    if (!setModel(g_gpa, s)) return out("error malformed menu", .{});
    var b: [64]u8 = undefined;
    var t: Text = .{ .buf = &b };
    t.add("(uint32 ");
    t.int(revision);
    t.add(", int32 0)");
    signal(menu_path, menu_iface, "LayoutUpdated", parsed(&t, "(ui)"));
    signal(sni_path, sni_iface, "NewToolTip", null);
}

fn onStdin(fd: c_int, cond: c_uint, _: ?*anyopaque) callconv(.c) gboolean {
    _ = cond;
    var chunk: [4096]u8 = undefined;
    const n = read(fd, &chunk, chunk.len);
    if (n <= 0) _exit(0); // EOF / HUP: the daemon is gone
    for (chunk[0..@intCast(n)]) |ch| {
        if (ch == '\n') {
            if (!line_skip) onLine(line_buf[0..line_len]);
            line_len = 0;
            line_skip = false;
        } else if (line_len < max_line) {
            line_buf[line_len] = ch;
            line_len += 1;
        } else line_skip = true;
    }
    return 1;
}

/// loadIcon reads the daemon's icon file: u32be width, u32be height, then w*h ARGB32 (network
/// order) bytes. Anything else = no pixmap (IconName only).
fn loadIcon(gpa: std.mem.Allocator, path: [*:0]const u8) void {
    const fd = open(path, 0); // O_RDONLY
    if (fd < 0) return;
    defer _ = close(fd);
    var hdr: [8]u8 = undefined;
    if (read(fd, &hdr, 8) != 8) return;
    const w = std.mem.readInt(u32, hdr[0..4], .big);
    const h = std.mem.readInt(u32, hdr[4..8], .big);
    if (w == 0 or h == 0 or w > 256 or h > 256) return;
    const len: usize = @as(usize, w) * h * 4;
    const px = gpa.alloc(u8, len) catch return;
    var got: usize = 0;
    while (got < len) {
        const n = read(fd, px.ptr + got, len - got);
        if (n <= 0) return;
        got += @intCast(n);
    }
    icon = px;
    icon_w = @intCast(w);
    icon_h = @intCast(h);
}

/// run is `rave-shell --tray [icon]`: never returns.
pub fn run(gpa: std.mem.Allocator, icon_path: ?[*:0]const u8) noreturn {
    g_gpa = gpa;
    if (load()) |missing| {
        out("error missing {s}", .{missing});
        _exit(3);
    }
    if (icon_path) |p| loadIcon(gpa, p);
    var err: ?*anyopaque = null;
    conn = api.g_bus_get_sync(2, null, &err); // G_BUS_TYPE_SESSION
    if (conn == null) {
        out("error no session bus", .{});
        _exit(4);
    }
    const node = api.g_dbus_node_info_new_for_xml(introspection, &err) orelse {
        out("error introspection", .{});
        _exit(5);
    };
    const a = api.g_dbus_connection_register_object(conn, sni_path, api.g_dbus_node_info_lookup_interface(node, sni_iface), &vtable, null, null, &err);
    const b = api.g_dbus_connection_register_object(conn, menu_path, api.g_dbus_node_info_lookup_interface(node, menu_iface), &vtable, null, null, &err);
    if (a == 0 or b == 0) {
        out("error register object", .{});
        _exit(5);
    }
    _ = api.g_unix_fd_add(0, 1 | 8 | 16, onStdin, null); // G_IO_IN | G_IO_ERR | G_IO_HUP
    _ = api.g_bus_watch_name_on_connection(conn, watcher, 0, onWatcher, onWatcherGone, null, null);
    api.g_main_loop_run(api.g_main_loop_new(null, 0));
    _exit(0);
}

// ── tests (no D-Bus needed: text building + model parse) ─────────────────────

test "layout text: separators, toggles, submenus, escaping" {
    try std.testing.expect(setModel(std.testing.allocator,
        \\{"tip":"t","items":[{"id":1,"label":"Open"},{"id":2,"sep":true},
        \\{"id":3,"label":"Cam 'C920'","toggle":2},{"id":4,"label":"Twitch"},
        \\{"id":5,"parent":4,"label":"A\\B","disabled":true}]}
    ));
    defer {
        model_arena.?.deinit();
        model_arena = null;
        model = .{};
    }
    var buf: [4096]u8 = undefined;
    var t: Text = .{ .buf = &buf };
    const rev = revision;
    layoutText(&t, 0);
    var want_buf: [600]u8 = undefined;
    const want = try std.fmt.bufPrint(&want_buf, "(uint32 {d}, (int32 0, {{'children-display': <'submenu'>}}, [" ++
        "<(int32 1, {{'label': <'Open'>}}, @av [])>, " ++
        "<(int32 2, {{'type': <'separator'>}}, @av [])>, " ++
        "<(int32 3, {{'label': <'Cam \\'C920\\''>, 'toggle-type': <'checkmark'>, 'toggle-state': <int32 1>}}, @av [])>, " ++
        "<(int32 4, {{'label': <'Twitch'>, 'children-display': <'submenu'>}}, " ++
        "[<(int32 5, {{'label': <'A\\\\B'>, 'enabled': <false>}}, @av [])>])>]))", .{rev});
    try std.testing.expectEqualStrings(want, buf[0..t.len]);
}

test "model: malformed and oversize are refused, old model kept" {
    try std.testing.expect(setModel(std.testing.allocator, "{\"items\":[{\"id\":7,\"label\":\"x\"}]}"));
    defer {
        model_arena.?.deinit();
        model_arena = null;
        model = .{};
    }
    try std.testing.expect(!setModel(std.testing.allocator, "{nope"));
    try std.testing.expectEqual(@as(usize, 1), model.items.len);
    try std.testing.expectEqual(@as(i32, 7), model.items[0].id);
}

test "text overflow yields no variant text" {
    var small: [8]u8 = undefined;
    var t: Text = .{ .buf = &small };
    t.add("0123456789");
    try std.testing.expect(t.z() == null);
}
