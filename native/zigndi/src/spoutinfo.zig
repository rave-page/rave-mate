//! spoutinfo.zig - pure parsing of the Spout registry (no OS calls; unit-tested).
//! SharedTextureInfo (280 B, x64): u32 shareHandle | u32 width | u32 height | u32 format | u32 usage |
//! 256 B description | u32 partnerId. Sender list "SpoutSenderNames": 256-byte slots, empty slot ends.

const std = @import("std");

pub const info_size = 280;
pub const name_len = 256;
pub const max_senders = 64;

pub const fmt_bgra: u32 = 87; // DXGI_FORMAT_B8G8R8A8_UNORM
pub const fmt_rgba: u32 = 28; // DXGI_FORMAT_R8G8B8A8_UNORM

pub const Info = struct {
    share: u32,
    w: u32,
    h: u32,
    fmt: u32,

    /// usable: non-zero handle, sane geometry, a format the video processor input takes.
    pub fn usable(i: Info) bool {
        return i.share != 0 and i.w >= 2 and i.h >= 2 and i.w <= 16384 and i.h <= 16384 and
            (i.fmt == fmt_bgra or i.fmt == fmt_rgba or i.fmt == 0);
    }

    /// sameGeneration: an unchanged share handle + geometry means the texture we opened is still it.
    pub fn sameGeneration(a: Info, b: Info) bool {
        return a.share == b.share and a.w == b.w and a.h == b.h and a.fmt == b.fmt;
    }
};

/// parseInfo decodes the first 16 bytes of a SharedTextureInfo block.
pub fn parseInfo(b: []const u8) ?Info {
    if (b.len < 16) return null;
    return .{
        .share = std.mem.readInt(u32, b[0..4], .little),
        .w = std.mem.readInt(u32, b[4..8], .little),
        .h = std.mem.readInt(u32, b[8..12], .little),
        .fmt = std.mem.readInt(u32, b[12..16], .little),
    };
}

/// listHas reports whether a sender-name list buffer contains name.
pub fn listHas(buf: []const u8, name: []const u8) bool {
    const slots = buf.len / name_len;
    var i: usize = 0;
    while (i < slots and buf[i * name_len] != 0) : (i += 1) {
        const s = buf[i * name_len ..][0..name_len];
        if (std.mem.eql(u8, s[0 .. std.mem.indexOfScalar(u8, s, 0) orelse name_len], name)) return true;
    }
    return false;
}

/// evenDim rounds a dimension down to even (NV12 is 4:2:0).
pub fn evenDim(v: u32) u32 {
    return v & ~@as(u32, 1);
}

test "parseInfo reads the keeper's SharedTextureInfo layout" {
    var b: [info_size]u8 = @splat(0);
    std.mem.writeInt(u32, b[0..4], 0xc0002042, .little);
    std.mem.writeInt(u32, b[4..8], 1280, .little);
    std.mem.writeInt(u32, b[8..12], 720, .little);
    std.mem.writeInt(u32, b[12..16], 87, .little);
    const i = parseInfo(&b).?;
    try std.testing.expectEqual(@as(u32, 0xc0002042), i.share);
    try std.testing.expectEqual(@as(u32, 1280), i.w);
    try std.testing.expectEqual(@as(u32, 720), i.h);
    try std.testing.expect(i.usable());
    try std.testing.expect(parseInfo(b[0..8]) == null);
    var j = i;
    try std.testing.expect(i.sameGeneration(j));
    j.share = 0x80000242;
    try std.testing.expect(!i.sameGeneration(j)); // handle change = sender re-created: reopen
    j = i;
    j.w = 1920;
    try std.testing.expect(!i.sameGeneration(j));
    try std.testing.expect(!(Info{ .share = 0, .w = 1, .h = 1, .fmt = 87 }).usable());
    try std.testing.expect(!(Info{ .share = 5, .w = 64, .h = 64, .fmt = 10 }).usable()); // RGBA16F: not taken
}

test "listHas scans slots until the empty terminator" {
    var buf: [4 * name_len]u8 = @splat(0);
    @memcpy(buf[0..9], "Arena Out");
    @memcpy(buf[name_len..][0..20], "rave-mate link cam A");
    try std.testing.expect(listHas(&buf, "rave-mate link cam A"));
    try std.testing.expect(!listHas(&buf, "rave-mate link cam"));
    @memcpy(buf[3 * name_len ..][0..5], "ghost"); // after the terminator: not listed
    try std.testing.expect(!listHas(&buf, "ghost"));
    try std.testing.expectEqual(@as(u32, 1080), evenDim(1081));
}
