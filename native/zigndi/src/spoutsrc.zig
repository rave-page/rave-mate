//! spoutsrc.zig - Windows frame source: one Spout sender -> NV12 in CPU-mapped staging memory.
//!
//! Per sender GENERATION (share handle + geometry, re-read from the sender's info map): one D3D11
//! device on the adapter that can open the handle, OpenSharedResource ONCE, one video processor
//! BGRA -> NV12 (BT.709, limited range out, auto processing off), one NV12 render target and TWO
//! NV12 staging textures (ping-pong for NDI async send). Per frame: access mutex (bounded wait,
//! skip on timeout) -> VideoProcessorBlt -> Flush -> release -> CopyResource to staging -> Map.
//!
//! Bounded: exactly 2 staging textures per sender, nothing queued. Drop policy: a frame that cannot
//! get the mutex in acquire_ms is skipped (counted), never retried; at most one frame is in NDI's
//! hands while the next is prepared, the older mapping is released right after the next send.

const std = @import("std");
const d3d = @import("d3d11");
const si = @import("spoutinfo.zig");

extern "kernel32" fn OpenFileMappingA(u32, i32, [*:0]const u8) callconv(.winapi) ?*anyopaque;
extern "kernel32" fn MapViewOfFile(*anyopaque, u32, u32, u32, usize) callconv(.winapi) ?[*]u8;
extern "kernel32" fn UnmapViewOfFile(*const anyopaque) callconv(.winapi) i32;
extern "kernel32" fn OpenMutexA(u32, i32, [*:0]const u8) callconv(.winapi) ?*anyopaque;
extern "kernel32" fn WaitForSingleObject(*anyopaque, u32) callconv(.winapi) u32;
extern "kernel32" fn ReleaseMutex(*anyopaque) callconv(.winapi) i32;
extern "kernel32" fn CloseHandle(*anyopaque) callconv(.winapi) i32;
extern "d3d11" fn D3D11CreateDevice(?*anyopaque, u32, ?*anyopaque, u32, ?*const anyopaque, u32, u32, *?*d3d.ID3D11Device, ?*u32, *?*d3d.ID3D11DeviceContext) callconv(.winapi) d3d.HRESULT;
extern "dxgi" fn CreateDXGIFactory1(*const d3d.GUID, *?*anyopaque) callconv(.winapi) d3d.HRESULT;

const FILE_MAP_READ: u32 = 4;
const SYNCHRONIZE: u32 = 0x00100000;
const MUTEX_MODIFY_STATE: u32 = 1;
const WAIT_OBJECT_0: u32 = 0;
const WAIT_ABANDONED: u32 = 0x80;

/// acquire_ms bounds the access-mutex wait: the decode child holds it for one queued Blt; a longer
/// wait would serialise us against every other receiver. Timeout = skip this frame.
pub const acquire_ms: u32 = 4;
/// resolve_ns: how often the registry (name list + info map) is re-read in full. Between resolves
/// the held info view is compared every tick (handle change -> reopen within one frame).
const resolve_ns: u64 = std.time.ns_per_s;
/// retry_ns: back-off after a failed open (driver refusal must not become a per-tick hot loop).
const retry_ns: u64 = 2 * std.time.ns_per_s;

/// metadata: NDI assumes Rec.2020 for UHD unless told; we always encode BT.709.
pub const color_meta: [:0]const u8 = "<ndi_color_info primaries=\"bt_709\" transfer=\"bt_709\" matrix=\"bt_709\" />";

pub const Frame = struct { data: [*]const u8, stride: u32, w: u32, h: u32 };

pub const Grab = union(enum) {
    frame: Frame,
    nosender,
    mutex_timeout,
    /// flush_first: the generation must be torn down while NDI may still read a mapped buffer -
    /// the caller flushes the async send (send NULL), calls flushed(), then acquires again.
    flush_first,
    err: []const u8,
};

const Gen = struct {
    dev: *d3d.ID3D11Device,
    ctx: *d3d.ID3D11DeviceContext,
    vdev: *d3d.ID3D11VideoDevice,
    vctx: *d3d.ID3D11VideoContext,
    vpe: *anyopaque,
    vproc: *anyopaque,
    src: *anyopaque, // opened shared texture
    in_view: *anyopaque,
    nv12: *anyopaque,
    out_view: *anyopaque,
    stage: [2]*anyopaque,
    kmutex: ?*d3d.IDXGIKeyedMutex,
    info: si.Info,
    w: u32,
    h: u32,
};

pub const Source = struct {
    name_z: [si.name_len + 32]u8 = @splat(0),
    name_len: usize = 0,
    fps: u32 = 60,
    gen: ?Gen = null,
    info_map: ?*anyopaque = null,
    info_view: ?[*]u8 = null,
    names_map: ?*anyopaque = null,
    names_view: ?[*]u8 = null,
    amutex: ?*anyopaque = null,
    mapped: [2]bool = .{ false, false },
    cur: usize = 1, // staging index last handed to NDI (next frame uses cur ^ 1)
    next: usize = 0,
    last_resolve: u64 = 0,
    fail_until: u64 = 0,
    dying: bool = false,
    adapter: [128]u8 = @splat(0),
    adapter_len: usize = 0,
    /// opens counts generations opened (the caller re-checks the frame event when it changes).
    opens: u32 = 0,

    pub fn init(sender: []const u8, fps: u32) Source {
        var s = Source{ .fps = fps };
        const n = @min(sender.len, si.name_len - 1);
        @memcpy(s.name_z[0..n], sender[0..n]);
        s.name_len = n;
        return s;
    }

    fn senderName(s: *const Source) []const u8 {
        return s.name_z[0..s.name_len];
    }

    pub fn adapterName(s: *const Source) []const u8 {
        return s.adapter[0..s.adapter_len];
    }

    pub fn deinit(s: *Source) void {
        s.flushed();
        s.dropGen();
        s.closeInfo();
        if (s.names_view) |v| _ = UnmapViewOfFile(v);
        if (s.names_map) |m| _ = CloseHandle(m);
        s.names_view = null;
        s.names_map = null;
    }

    fn closeInfo(s: *Source) void {
        if (s.info_view) |v| _ = UnmapViewOfFile(v);
        if (s.info_map) |m| _ = CloseHandle(m);
        if (s.amutex) |m| _ = CloseHandle(m);
        s.info_view = null;
        s.info_map = null;
        s.amutex = null;
    }

    /// readRegistry returns the sender's current info if it is listed and its info map exists.
    fn readRegistry(s: *Source) ?si.Info {
        if (s.names_view == null) {
            const m = OpenFileMappingA(FILE_MAP_READ, 0, "SpoutSenderNames") orelse return null;
            s.names_view = MapViewOfFile(m, FILE_MAP_READ, 0, 0, si.max_senders * si.name_len) orelse {
                _ = CloseHandle(m);
                return null;
            };
            s.names_map = m;
        }
        if (!si.listHas(s.names_view.?[0 .. si.max_senders * si.name_len], s.senderName())) return null;
        // Re-open the info map every resolve: a held handle would keep a dead sender's map alive.
        s.closeInfo();
        const im = OpenFileMappingA(FILE_MAP_READ, 0, @ptrCast(&s.name_z)) orelse return null;
        const iv = MapViewOfFile(im, FILE_MAP_READ, 0, 0, si.info_size) orelse {
            _ = CloseHandle(im);
            return null;
        };
        s.info_map, s.info_view = .{ im, iv };
        var mb: [si.name_len + 40]u8 = undefined;
        const mz = std.fmt.bufPrintZ(&mb, "{s}_SpoutAccessMutex", .{s.senderName()}) catch return null;
        s.amutex = OpenMutexA(SYNCHRONIZE | MUTEX_MODIFY_STATE, 0, mz.ptr);
        return si.parseInfo(iv[0..16]);
    }

    /// acquire produces the next NV12 frame (or says why not). Called once per tick.
    pub fn acquire(s: *Source, now: u64) Grab {
        if (s.dying) return s.teardown(); // teardown decided before a flush: finish it, never re-read
        var want: ?si.Info = null;
        if (s.gen == null or now -% s.last_resolve >= resolve_ns) {
            s.last_resolve = now;
            want = s.readRegistry();
            if (want == null or !want.?.usable()) {
                if (s.gen != null) return s.teardown();
                return .nosender;
            }
        } else if (s.info_view) |v| {
            want = si.parseInfo(v[0..16]); // cheap per-tick generation check
        }
        if (s.gen) |g| {
            if (want) |w| if (!g.info.sameGeneration(w)) return s.teardown();
        } else {
            if (now < s.fail_until) return .{ .err = "open backoff" };
            s.openGen(want.?) catch |e| {
                s.fail_until = now + retry_ns;
                return .{ .err = @errorName(e) };
            };
        }
        return s.frame();
    }

    fn teardown(s: *Source) Grab {
        if (s.mapped[0] or s.mapped[1]) {
            s.dying = true;
            return .flush_first;
        }
        s.dying = false;
        s.dropGen();
        s.closeInfo(); // a held map would keep a vanished sender's info alive
        return .nosender;
    }

    /// afterSend: NDI accepted the frame from staging[next]; it released the PREVIOUS buffer, so unmap it.
    pub fn afterSend(s: *Source) void {
        const g = s.gen orelse return;
        if (s.mapped[s.cur]) {
            g.ctx.v.Unmap(@ptrCast(g.ctx), g.stage[s.cur], 0);
            s.mapped[s.cur] = false;
        }
        s.cur = s.next;
    }

    /// unsent: the frame mapped by acquire was not handed to NDI - unmap it, keep the older one.
    pub fn unsent(s: *Source) void {
        const g = s.gen orelse return;
        if (s.mapped[s.next]) {
            g.ctx.v.Unmap(@ptrCast(g.ctx), g.stage[s.next], 0);
            s.mapped[s.next] = false;
        }
    }

    /// flushed: NDI holds no buffer any more (after send(NULL)) - unmap everything.
    pub fn flushed(s: *Source) void {
        const g = s.gen orelse return;
        for (0..2) |i| if (s.mapped[i]) {
            g.ctx.v.Unmap(@ptrCast(g.ctx), g.stage[i], 0);
            s.mapped[i] = false;
        };
    }

    fn lock(s: *Source, g: Gen) bool {
        if (g.kmutex) |k| {
            const hr = k.v.AcquireSync(@ptrCast(k), 0, acquire_ms);
            return hr == 0 or hr == d3d.WAIT_ABANDONED;
        }
        if (s.amutex) |m| {
            const r = WaitForSingleObject(m, acquire_ms);
            return r == WAIT_OBJECT_0 or r == WAIT_ABANDONED;
        }
        return true; // sender without any sync object: read unsynchronised (tearing possible, never a hang)
    }

    fn unlock(s: *Source, g: Gen) void {
        if (g.kmutex) |k| {
            _ = k.v.ReleaseSync(@ptrCast(k), 0);
            return;
        }
        if (s.amutex) |m| _ = ReleaseMutex(m);
    }

    fn frame(s: *Source) Grab {
        const g = s.gen.?;
        const i = s.cur ^ 1;
        if (s.mapped[i]) { // defensive: never re-map a buffer NDI may own
            return .{ .err = "staging busy" };
        }
        if (!s.lock(g)) return .mutex_timeout;
        const stream = d3d.D3D11_VIDEO_PROCESSOR_STREAM{ .Enable = 1, .OutputIndex = 0, .InputFrameOrField = 0, .PastFrames = 0, .FutureFrames = 0, .pInputSurface = g.in_view };
        const hr = g.vctx.v.VideoProcessorBlt(@ptrCast(g.vctx), g.vproc, g.out_view, 0, 1, &stream);
        // Flush inside the lock: the writer is another process and a named mutex carries no implicit
        // submit; this only queues the Blt (no wait), same discipline as the decode child.
        g.ctx.v.Flush(@ptrCast(g.ctx));
        s.unlock(g);
        if (d3d.failed(hr)) return .{ .err = "VideoProcessorBlt" };
        g.ctx.v.CopyResource(@ptrCast(g.ctx), g.stage[i], g.nv12);
        var m = d3d.MAPPED_SUBRESOURCE{ .pData = null, .RowPitch = 0, .DepthPitch = 0 };
        if (d3d.failed(g.ctx.v.Map(@ptrCast(g.ctx), g.stage[i], 0, d3d.MAP_READ, 0, &m)) or m.pData == null) return .{ .err = "Map" };
        s.mapped[i] = true;
        s.next = i;
        // Mapped NV12 staging: Y rows at RowPitch, UV plane at RowPitch*h - NDI's NV12 layout
        // (p_uv = p_y + stride*yres), proven by --recv-check, not assumed.
        return .{ .frame = .{ .data = m.pData.?, .stride = m.RowPitch, .w = g.w, .h = g.h } };
    }

    fn dropGen(s: *Source) void {
        const g = s.gen orelse return;
        rel(g.stage[0]);
        rel(g.stage[1]);
        rel(g.out_view);
        rel(g.nv12);
        rel(g.in_view);
        if (g.kmutex) |k| rel(k);
        rel(g.src);
        rel(g.vproc);
        rel(g.vpe);
        rel(g.vctx);
        rel(g.vdev);
        g.ctx.v.Flush(@ptrCast(g.ctx));
        rel(g.ctx);
        rel(g.dev);
        s.gen = null;
        s.mapped = .{ false, false };
        s.cur = 1;
    }

    const OpenError = error{ NoAdapter, OpenShared, NoVideo, VpFormat, VpCreate, InputView, Texture, OutputView };

    /// openGen opens the sender's texture on the first hardware adapter that accepts its handle and
    /// builds the per-generation conversion objects.
    fn openGen(s: *Source, info: si.Info) OpenError!void {
        var dev: *d3d.ID3D11Device = undefined;
        var ctx: *d3d.ID3D11DeviceContext = undefined;
        var src: *anyopaque = undefined;
        try s.openOnAdapter(info.share, &dev, &ctx, &src);
        var ok = false;
        defer if (!ok) {
            rel(src);
            rel(ctx);
            rel(dev);
        };
        const st: *d3d.ID3D11Texture2D = @ptrCast(@alignCast(src));
        var td: d3d.D3D11_TEXTURE2D_DESC = undefined;
        st.v.GetDesc(@ptrCast(st), &td);
        const w = si.evenDim(td.Width);
        const h = si.evenDim(td.Height);

        var km: ?*d3d.IDXGIKeyedMutex = null;
        var kraw: ?*anyopaque = null;
        if (!d3d.failed(d3d.qi(src, &d3d.IID_IDXGIKeyedMutex, &kraw)) and kraw != null) km = @ptrCast(@alignCast(kraw.?));
        errdefer if (km) |k| rel(k);

        var vraw: ?*anyopaque = null;
        if (d3d.failed(d3d.qi(dev, &d3d.IID_ID3D11VideoDevice, &vraw)) or vraw == null) return error.NoVideo;
        const vdev: *d3d.ID3D11VideoDevice = @ptrCast(@alignCast(vraw.?));
        errdefer rel(vdev);
        var craw: ?*anyopaque = null;
        if (d3d.failed(d3d.qi(ctx, &d3d.IID_ID3D11VideoContext, &craw)) or craw == null) return error.NoVideo;
        const vctx: *d3d.ID3D11VideoContext = @ptrCast(@alignCast(craw.?));
        errdefer rel(vctx);

        const cd = d3d.D3D11_VIDEO_PROCESSOR_CONTENT_DESC{ .InputFrameFormat = 0, .InputFrameRate = .{ .Numerator = s.fps, .Denominator = 1 }, .InputWidth = td.Width, .InputHeight = td.Height, .OutputFrameRate = .{ .Numerator = s.fps, .Denominator = 1 }, .OutputWidth = w, .OutputHeight = h, .Usage = 0 };
        var vpe_raw: ?*anyopaque = null;
        if (d3d.failed(vdev.v.CreateVideoProcessorEnumerator(@ptrCast(vdev), &cd, &vpe_raw)) or vpe_raw == null) return error.VpCreate;
        const vpe = vpe_raw.?;
        errdefer rel(vpe);
        const en: *d3d.ID3D11VideoProcessorEnumerator = @ptrCast(@alignCast(vpe));
        var fin: u32 = 0;
        var fout: u32 = 0;
        _ = en.v.CheckVideoProcessorFormat(@ptrCast(en), td.Format, &fin);
        _ = en.v.CheckVideoProcessorFormat(@ptrCast(en), d3d.DXGI_FORMAT_NV12, &fout);
        if (fin & d3d.D3D11_VIDEO_PROCESSOR_FORMAT_SUPPORT_INPUT == 0 or fout & d3d.VP_FORMAT_SUPPORT_OUTPUT == 0) return error.VpFormat;
        var vp_raw: ?*anyopaque = null;
        if (d3d.failed(vdev.v.CreateVideoProcessor(@ptrCast(vdev), vpe, 0, &vp_raw)) or vp_raw == null) return error.VpCreate;
        const vproc = vp_raw.?;
        errdefer rel(vproc);

        const ivd = d3d.VPIV_DESC{ .FourCC = 0, .ViewDimension = d3d.D3D11_VPIV_DIMENSION_TEXTURE2D, .MipSlice = 0, .ArraySlice = 0 };
        var iv: ?*anyopaque = null;
        if (d3d.failed(vdev.v.CreateVideoProcessorInputView(@ptrCast(vdev), src, vpe, &ivd, &iv)) or iv == null) return error.InputView;
        errdefer rel(iv.?);

        var ntd = d3d.D3D11_TEXTURE2D_DESC{ .Width = w, .Height = h, .MipLevels = 1, .ArraySize = 1, .Format = d3d.DXGI_FORMAT_NV12, .SampleCount = 1, .SampleQuality = 0, .Usage = d3d.USAGE_DEFAULT, .BindFlags = d3d.D3D11_BIND_RENDER_TARGET, .CPUAccessFlags = 0, .MiscFlags = 0 };
        var nv: ?*anyopaque = null;
        if (d3d.failed(dev.v.CreateTexture2D(@ptrCast(dev), &ntd, null, &nv)) or nv == null) return error.Texture;
        errdefer rel(nv.?);
        const ovd = d3d.VPOV_DESC{ .ViewDimension = d3d.D3D11_VPOV_DIMENSION_TEXTURE2D, .a = 0, .b = 0, .c = 0 };
        var ov: ?*anyopaque = null;
        if (d3d.failed(vdev.v.CreateVideoProcessorOutputView(@ptrCast(vdev), nv.?, vpe, &ovd, &ov)) or ov == null) return error.OutputView;
        errdefer rel(ov.?);
        ntd.Usage = d3d.USAGE_STAGING;
        ntd.BindFlags = 0;
        ntd.CPUAccessFlags = d3d.CPU_ACCESS_READ;
        var st0: ?*anyopaque = null;
        var st1: ?*anyopaque = null;
        if (d3d.failed(dev.v.CreateTexture2D(@ptrCast(dev), &ntd, null, &st0)) or st0 == null) return error.Texture;
        errdefer rel(st0.?);
        if (d3d.failed(dev.v.CreateTexture2D(@ptrCast(dev), &ntd, null, &st1)) or st1 == null) return error.Texture;

        // Colour: input = full-range RGB (bits 0); output = YCbCr BT.709 (bit2) nominal 16-235 (bits4-5 = 1).
        vctx.v.VideoProcessorSetStreamColorSpace(@ptrCast(vctx), vproc, 0, &.{ .bits = 0 });
        vctx.v.VideoProcessorSetOutputColorSpace(@ptrCast(vctx), vproc, &.{ .bits = 0x4 | 0x10 });
        vctx.v.VideoProcessorSetStreamAutoProcessingMode(@ptrCast(vctx), vproc, 0, 0);

        s.gen = .{ .dev = dev, .ctx = ctx, .vdev = vdev, .vctx = vctx, .vpe = vpe, .vproc = vproc, .src = src, .in_view = iv.?, .nv12 = nv.?, .out_view = ov.?, .stage = .{ st0.?, st1.? }, .kmutex = km, .info = info, .w = w, .h = h };
        s.mapped = .{ false, false };
        s.cur = 1;
        ok = true;
        s.opens +%= 1;
    }

    fn openOnAdapter(s: *Source, share: u32, dev_out: **d3d.ID3D11Device, ctx_out: **d3d.ID3D11DeviceContext, src_out: **anyopaque) OpenError!void {
        var fraw: ?*anyopaque = null;
        if (d3d.failed(CreateDXGIFactory1(&d3d.IID_IDXGIFactory1, &fraw)) or fraw == null) return error.NoAdapter;
        const fac: *d3d.IDXGIFactory1 = @ptrCast(@alignCast(fraw.?));
        defer rel(fac);
        var any_hw = false;
        var i: u32 = 0;
        while (i < 8) : (i += 1) {
            var ad: ?*d3d.IDXGIAdapter1 = null;
            if (d3d.failed(fac.v.EnumAdapters1(@ptrCast(fac), i, &ad)) or ad == null) break;
            defer rel(ad.?);
            var desc: d3d.DXGI_ADAPTER_DESC1 = undefined;
            if (d3d.failed(ad.?.v.GetDesc1(@ptrCast(ad.?), &desc)) or desc.Flags & d3d.DXGI_ADAPTER_FLAG_SOFTWARE != 0) continue;
            var dev: ?*d3d.ID3D11Device = null;
            var ctx: ?*d3d.ID3D11DeviceContext = null;
            const flags = d3d.D3D11_CREATE_DEVICE_BGRA_SUPPORT | d3d.D3D11_CREATE_DEVICE_VIDEO_SUPPORT;
            if (d3d.failed(D3D11CreateDevice(ad.?, d3d.D3D_DRIVER_TYPE_UNKNOWN, null, flags, null, 0, d3d.D3D11_SDK_VERSION, &dev, null, &ctx)) or dev == null or ctx == null) continue;
            any_hw = true;
            var tex: ?*anyopaque = null;
            const hr = dev.?.v.OpenSharedResource(@ptrCast(dev.?), @ptrFromInt(@as(usize, share)), &d3d.IID_ID3D11Texture2D, &tex);
            if (d3d.failed(hr) or tex == null) {
                rel(ctx.?);
                rel(dev.?);
                continue;
            }
            var n: usize = 0;
            for (desc.Description) |c| {
                if (c == 0 or n >= s.adapter.len) break;
                s.adapter[n] = if (c < 128 and c >= 32 and c != '"' and c != '\\') @intCast(c) else '?';
                n += 1;
            }
            s.adapter_len = n;
            dev_out.*, ctx_out.*, src_out.* = .{ dev.?, ctx.?, tex.? };
            return;
        }
        return if (any_hw) error.OpenShared else error.NoAdapter;
    }
};

fn rel(p: anytype) void {
    d3d.release(p);
}
