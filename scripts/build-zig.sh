#!/usr/bin/env bash
# Builds the ravezig native core (native/zigcore) for zigdsp-tagged Go builds.
# Requires zig >= 0.16 on PATH (winget zig.zig / https://ziglang.org/download).
# Outputs: native/zigcore/zig-out/lib/libravezig.a (cgo links via -L -lravezig)
#          native/zigcore/zig-out/bin/rave-probe[.exe] (P4 probe worker exe,
#          opt-in via config features.workers.probeExe).
set -euo pipefail
# Absolute repo root, resolved BEFORE the script starts cd-ing between native/*/zig-out/{lib,bin}.
# Embed staging used a relative path and silently wrote native/internal/... from one of those
# subdirs; the go:embed then failed in CI with "no matching files found". Count no more dots.
ROOT=$(cd "$(dirname "$0")/.." && pwd)
cd "$(dirname "$0")/../native/zigcore"

ZIG="${ZIG:-zig}"
if ! command -v "$ZIG" >/dev/null 2>&1; then
  # winget install location fallback (dev machines)
  ZIG="$(ls -d "$LOCALAPPDATA"/Microsoft/WinGet/Links/zig 2>/dev/null || true)"
  [ -n "$ZIG" ] || { echo "zig not found — install zig >= 0.16" >&2; exit 1; }
fi

ver="$("$ZIG" version)"
case "$ver" in
  0.1[6-9].*|[1-9].*) ;;
  *) echo "zig $ver too old — need >= 0.16" >&2; exit 1 ;;
esac

target=""
case "${GOOS:-$(uname -s | tr '[:upper:]' '[:lower:]')}" in
  windows|msys*|mingw*) target="x86_64-windows-gnu" ;;
  linux) target="x86_64-linux-gnu" ;;
  darwin) target="aarch64-macos" ;;
esac

"$ZIG" build -Drelease ${target:+-Dtarget=$target}
# zig names gnu-target static libs <name>.lib on Windows; cgo -l wants libravezig.a
cd zig-out/lib
case "$target" in *windows*|"") if [ -f ravezig.lib ]; then cp -f ravezig.lib libravezig.a; fi ;; *) rm -f ravezig.lib ;; esac
ls -la . ../bin
echo "ravezig + rave-probe built ($ver, ${target:-native})"

# ── raveui webui render lib (native/zigui, tag zigui) — appended block; zigcore lines
# above stay untouched. cwd here is native/zigcore/zig-out/lib.
cd ../../../zigui
"$ZIG" build -Drelease ${target:+-Dtarget=$target}
cd zig-out/lib
case "$target" in *windows*|"") if [ -f raveui.lib ]; then cp -f raveui.lib libraveui.a; fi ;; *) rm -f raveui.lib ;; esac
ls -la ../bin 2>/dev/null || ls -la
# zig-out/bin/rave-shell.exe (windows targets): B6 PSH1 window child and the DEFAULT window host
# (features.ui.shellImpl=""|"zig"). Staged for go:embed (tag `shellembed`) for the same reason as the
# encoder child: the self-updater swaps only the main exe and consumes no feed assets, so a
# sidecar-only copy would reach fresh installer runs and nothing else.
case "$target" in
  *windows*|"")
    if [ -f ../bin/rave-shell.exe ]; then
      mkdir -p "$ROOT/internal/webui/embedded"
      cp -f ../bin/rave-shell.exe "$ROOT/internal/webui/embedded/rave-shell.exe"
      echo "rave-shell embed-staged"
    else
      echo "WARNING: native/zigui/zig-out/bin/rave-shell.exe absent - builds will fall back to the in-process Go window" >&2
    fi
    ;;
  *linux*)
    # Linux rave-shell (GTK 4 + WebKitGTK 6.0, dlopen'ed - links only libc): the window a headless
    # --service opens for a desktop launch (Linux attach). Embedded (tag shellembed) because the
    # Linux self-updater replaces ONE binary.
    if [ -f ../bin/rave-shell ]; then
      mkdir -p "$ROOT/internal/webui/embedded"
      cp -f ../bin/rave-shell "$ROOT/internal/webui/embedded/rave-shell"
      echo "rave-shell (linux) embed-staged"
    else
      echo "WARNING: native/zigui/zig-out/bin/rave-shell absent - shellembed builds will fail; attach unavailable" >&2
    fi
    ;;
esac
echo "raveui + rave-shell built ($ver, ${target:-native})"

# --- zigvr: VR-overlay raster lib (native/zigvr → libravevr.a, Go tag `zigvr`) ---
cd ../../../zigvr
"$ZIG" build -Drelease ${target:+-Dtarget=$target}
cd zig-out/lib
case "$target" in *windows*|"") if [ -f ravevr.lib ]; then cp -f ravevr.lib libravevr.a; fi ;; *) rm -f ravevr.lib ;; esac
ls -la
echo "ravevr built ($ver, ${target:-native})"

# --- zigenc: per-adapter MF encoder child exe (native/zigenc → rave-mate-enc.exe) ---
# Windows-only (Media Foundation); ship beside rave-mate.exe. Supervised by the media
# child; a vendor-driver fault kills only this exe.
case "$target" in
  *windows*|"")
    cd ../../../zigenc
    "$ZIG" build -Drelease ${target:+-Dtarget=$target}
    ls -la zig-out/bin
    # stage for go:embed (tag `encembed`): self-updated installs get the child from
    # INSIDE rave-mate.exe (the self-updater swaps only the main exe)
    mkdir -p "$ROOT/internal/mfenc/embedded"
    cp -f zig-out/bin/rave-mate-enc.exe "$ROOT/internal/mfenc/embedded/rave-mate-enc.exe"
    echo "rave-mate-enc built + embed-staged ($ver, ${target:-native})"
    # --- zigkeeper: long-lived pure-D3D11 Spout sender host (native/zigkeeper → rave-mate-keeper.exe,
    # VRAM_FULL_CARD_POLICY 1b; config mediaLink.senderKeeper, default on). Ship beside rave-mate.exe.
    # Embed-staged like the encoder child (tag `encembed`): the self-updater swaps only the main exe.
    cd ../zigkeeper
    "$ZIG" build -Drelease ${target:+-Dtarget=$target}
    ls -la zig-out/bin
    mkdir -p "$ROOT/internal/senderkeeper/embedded"
    cp -f zig-out/bin/rave-mate-keeper.exe "$ROOT/internal/senderkeeper/embedded/rave-mate-keeper.exe"
    echo "rave-mate-keeper built + embed-staged ($ver, ${target:-native})"
    # --- zigndi: Spout -> NDI republisher (native/zigndi -> rave-mate-ndi.exe; config
    # mediaLink.ndiOutput, default off). NDI runtime is the user's install (loaded at run time).
    # Embed-staged like the keeper (tag `encembed`): the self-updater swaps only the main exe.
    cd ../zigndi
    "$ZIG" build -Drelease ${target:+-Dtarget=$target}
    ls -la zig-out/bin
    mkdir -p "$ROOT/internal/ndiout/embedded"
    cp -f zig-out/bin/rave-mate-ndi.exe "$ROOT/internal/ndiout/embedded/rave-mate-ndi.exe"
    echo "rave-mate-ndi built + embed-staged ($ver, ${target:-native})"
    cd ../zigenc
    ;;
esac

# --- zigvfx: open-standard video effects child exe (native/zigvfx → rave-mate-vfx) ---
# frei0r host (ISF next); cross-platform, no cgo. Ship beside rave-mate.exe; the Go
# `vfx` worker spawns it - a plugin crash kills only this exe.
cd "$ROOT/native/zigvfx"
"$ZIG" build -Drelease ${target:+-Dtarget=$target}
ls -la zig-out/bin
echo "rave-mate-vfx built ($ver, ${target:-native})"
