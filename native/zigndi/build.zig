const std = @import("std");

// rave-mate-ndi: republishes Spout senders as NDI(R) sources (D3D11 BGRA -> NV12 -> NDI async send).
// The NDI runtime is loaded at run time from the user's install (NDI_RUNTIME_DIR_V6/V5); nothing from
// the NDI SDK is vendored. NDI(R) is a registered trademark of Vizrt NDI AB. Windows-only front-end.
//   zig build -Drelease      Artifact: zig-out/bin/rave-mate-ndi.exe
pub fn build(b: *std.Build) void {
    const target = b.standardTargetOptions(.{});
    const optimize = b.standardOptimizeOption(.{ .preferred_optimize_mode = .ReleaseFast });
    if (target.result.os.tag != .windows) return;

    const d3d = b.createModule(.{
        .root_source_file = .{ .cwd_relative = b.pathJoin(&.{ b.build_root.path.?, "..", "zigd3d", "src", "d3d11.zig" }) },
        .target = target,
        .optimize = optimize,
    });
    // zigkeeper's pure helpers (Spout name list + SharedTextureInfo encode) for the diagnostic test
    // sender: one implementation of the registry format, not two.
    const keeper = b.createModule(.{
        .root_source_file = .{ .cwd_relative = b.pathJoin(&.{ b.build_root.path.?, "..", "zigkeeper", "src", "main.zig" }) },
        .target = target,
        .optimize = optimize,
    });
    keeper.addImport("d3d11", d3d);
    const mod = b.createModule(.{ .root_source_file = b.path("src/main.zig"), .target = target, .optimize = optimize });
    mod.addImport("d3d11", d3d);
    mod.addImport("keeper", keeper);
    mod.linkSystemLibrary("d3d11", .{});
    mod.linkSystemLibrary("dxgi", .{});
    const exe = b.addExecutable(.{ .name = "rave-mate-ndi", .root_module = mod });
    exe.subsystem = .Console; // stdio control plane; parent hides the window
    b.installArtifact(exe);

    const tests = b.addTest(.{ .root_module = mod });
    const test_step = b.step("test", "Run unit tests");
    test_step.dependOn(&b.addRunArtifact(tests).step);
}
