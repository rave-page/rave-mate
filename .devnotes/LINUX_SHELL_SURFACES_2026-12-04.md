# Linux shell native surfaces (2026-12-04)

Follow-up to `LINUX_SHELL_ATTACH_2026-12-04.md` (window child had no surfaces) and
`SDL_WEBVIEW_SURFACE_DESIGN.md` (Linux = "designed for, not built"). Scope cut by owner mid-task:
priority 1 only (registry backend + memory-texture path + test pattern + screenshot). Real feeders
(P2) and DMA-BUF (P3) are NOT built - requirements below.

## Investigation: what surfaces exist (Windows ground truth)

No live webcam / media-route / Spout / deck preview is a native surface on ANY platform. The full
list of `[data-surface]` declarers and their producers:

| Surface | Declared by | Producer (Windows) | Transport | Default |
|---|---|---|---|---|
| `__sfbg` canvas bg | `surfaces.js canvas()` whenever a content surface exists | none: solid colour = body's bg | n/a | auto |
| `test-hole` | `ctl surface-test on` → PSH1 `surfacetest` → `__sfTest` | solid colour, or `ctl surface-test card` = `worker surface` (testcard) | `surfacepub`: named D3D11 shared-texture ring (2 slots, keyed mutex) + `Local\rave-surface-<id>-ctl` page | test only |
| `mp-surface` editor fx preview | `render_player.go` / `player.zig` (`mpVidSurface`) | `worker vfx.surface` (ffmpeg → rave-mate-vfx → ffmpeg present → surfacepub) | same, BGRA, clock-slaved to the audio `<video>` | OFF (`features.editor.previewSurface`, needs `shellHosting=visual`) |

`internal/surfacepub/pub_other.go` is a stub: no producer can publish off Windows. Other "previews"
are plain DOM: motion avatar preview = Go raster → JPEG data-URI via eval (`moRunPreview`, works on
Linux unchanged), library art = `/img/` JPEG over the media server, flipbook = `<img>`. Webcam,
pwcapture, mediaroute pictures are never shown in the UI today (stats/text only; frames only via
`ctl frame-shot` PNGs). So "previews show nothing on Linux" is true only for the three rows above.

Linux source reality (sus = SENDER): pwcapture (PipeWire, SHM or DMA-BUF buffers, C shim in
`internal/pwcapture`), v4l2 webcam via ffmpeg, no Spout. A Linux preview of what is being sent is a
NEW UI capability (no view declares it) - needs a view hole + a producer, not just this backend.

## Page protocol (unchanged, shared)

`surfaces.js` (same file both OSes) → binding shim `window.__ravesurf` → `{m:'s', v:[{id,x,y,w,h,
fx,fy,fw,fh,vis,dpr,c,clk,clkp}], d}`; rects device px, `x..h` = visible (clipped by every scrolling
ancestor + viewport), `f*` = full rect. Reports rAF-coalesced, identical consecutive dropped, cap 8.
No create/destroy commands: appearance = open, disappearance = close; z = DOM order; page always
draws OVER surfaces (transparent hole). Child-side parse is now shared: `surfreport.zig`; crop math
shared: `surfgeom.zig` (lifted from winshell/surfsrc, Windows behaviour unchanged).

## Design as built

Backend (a) from the brief: GTK-native composition in the same window. Not SDL3 / Wayland
subsurface / GtkGLArea: those either cannot sit UNDER WebKit content (airspace, design §3.1/§8) or
need a GL context the default `allowGpu=false` window does not have; `GdkMemoryTexture` in a
`GtkPicture` works with any GSK renderer (cairo included) and every symbol is plain GTK 4.

```
GtkWindow → GtkOverlay (no main child)
  overlay[0] GtkFixed  surface layer   z BELOW, can_target=FALSE, clipped, not measured
  overlay[1] WebKitWebView             z ABOVE, background rgba(0,0,0,0), measured, gets all input
```

- Windows parity: surface BELOW page (DComp model). Page-above-surface is what every view uses
  (tooltips, modals, smart-select over the editor preview); proven by e2e (magenta div over pattern).
- Per surface 2 `GtkPicture` (content-fit FILL, can_target FALSE): `bg` = 1x1 colour
  `GdkMemoryTexture` stretched over the VISIBLE rect; `pic` = current frame CROPPED to the visible
  rect with a zero-copy sub-`GBytes` (`g_bytes_new_from_bytes` + stride) at the `planBlit` box -
  scrolled out = cropped, never squashed (same rule as Windows).
- Reconcile = `surfplan.zig` (pure): cap 8 drop-newest, never open hidden, close after open (a
  same-batch removal does not free a slot - Windows registry order), restack (`gtk_widget_insert_before
  (w, fixed, NULL)` in DOM order) only when the set changes.
- Reports applied inline in the script-message handler (GTK thread) - no hop.
- Present pump: `g_timeout_add(16 ms)` on the GTK thread, armed only while a surface has a source.
- Device px → logical: `/ dpr` (page CSS px == widget px at zoom 1).
- Runtime injection: `surfaces.js` appended to boot JS on Linux only when every surface symbol
  resolves (`host.surfacesAvailable()`); otherwise behaviour = pre-change (DOM only, shotres error).

### Frame path (memory textures)

`frameslot.Slot` per registry slot: producer `put()` / presenter `take()`, newest-wins.

| Cap | Value |
|---|---|
| surfaces | 8 (drop-newest, logged once) |
| frames per surface | ≤ 2: 1 pending in the slot + 1 on screen. `put` over an unread frame releases it (`dropped++`) |
| geometry | want clamped to ≤ 4096 per side and ≤ 3840x2160 px |
| bytes per surface | ≤ 2 · w·h·4 (66 MiB at the cap; 4.1 MB at 1280x400) |
| producer blocking | never: slot lock held for a pointer swap only |

Feeder today: in-shell TEST PATTERN generator thread (`RAVE_MATE_WEBVIEW_TEST_MODE=pattern`: every
surface whose id starts `test-`). Renders at the slot's wanted size (the FULL rect, like
`surfsrc.wants`), quadrants R/G/B/W + yellow bar sweeping the middle band, ~30 fps.

### Screenshot / surface-shot

Same PSH1 contract (`screenshot{rid,path,x,y,w,h}` → `shotres{rid[,err]}`, PNG via `png.zig`,
pixels never on the pipe; `w=-1` = crop to the surface presenting frames + log per-surface counters).
Implementation deviates from the brief on purpose: NOT `webkit_web_view_get_snapshot` + own
composite, but `gtk_widget_paintable_new(overlay)` → `gdk_paintable_snapshot` → the window's own
`GskRenderer` `render_texture` → `gdk_texture_download`. That renders what GTK actually composites
(page + surface layer in their real z-order) - a self-composite would pass even if the GtkPicture
never reached the screen (the "self-verifying false success" class). PrintWindow parity. Render on
the GTK thread, crop/encode/write on its own thread. Rect = overlay client area in device px
(Windows crops against the window rect incl. frame; Linux has no frame in the image).

### Probe

`rave-shell --probe` line gains ` surfaces=gtk-memtex` or ` surfaces=off(missing <sym>)`. A missing
surface symbol never fails the probe (attach still works, previews degrade). `attach.go` only checks
the `ok` prefix. Symbols (SApi, dlsym): `gtk_overlay_*`, `gtk_fixed_*`, `gtk_picture_*` (incl.
`set_content_fit`, GTK ≥ 4.8), `gtk_widget_paintable_new`, `gtk_snapshot_*`, `gsk_renderer_render_texture`,
`gdk_memory_texture_new`, `gdk_texture_download`, `g_bytes_*`, `webkit_web_view_set_background_color`.

## Per-surface-kind status on Linux

| Kind | Status | Why |
|---|---|---|
| solid colour (`__sfbg`, `test-hole` without pattern, letterbox) | WORKS | bg picture |
| test pattern (`RAVE_MATE_WEBVIEW_TEST_MODE=pattern`) | WORKS | e2e proves pixels |
| `ctl surface-test card` (testcard producer) | NOT APPLICABLE yet | `surfacepub` has no Linux publisher (D3D11 named textures) |
| editor fx preview (`mp-surface`) | DEGRADED: unchanged MSE `<video>` | gated on `shellHosting=visual` (Windows-only config) + no Linux publisher; the MSE path works on WebKitGTK as before |
| webcam / pwcapture / mediaroute live preview | NOT APPLICABLE | no view declares one on any OS; new capability |

## Runtime requirements

GTK ≥ 4.8 (content-fit), WebKitGTK 6.0. Tested GTK 4.24.2 + WebKitGTK 2.54.4 (Arch container);
sus has gtk4 4.24.1 + webkitgtk-6.0 2.54.2. No new packages, no new link deps (exe still libc only).

## Verified (2026-12-04, this branch)

- Zig: Windows `zig build test` (238 + 19 shell tests) + build; Linux-native shell test binary in
  the Arch container: 26/26 (surfreport parse/cap, surfplan lifecycle/cap/order, frameslot
  newest-wins/release/clamp, planBlit, pattern, PNG crop, pageMsg).
- Arch container (headless weston, scale 1), `e2e-linsurf/surf.py` against the real rave-shell:
  pattern at the eval'd `getBoundingClientRect` (all 4 quadrants, corners inside, background 3 px
  outside every edge); page element draws OVER the surface; surface-shot cropped to exactly 400x240
  and two shots 0.4 s apart differ (live pump); element scrolled 120 px → cropped at the scroll
  port with the quadrant boundary where it belongs (squash would put red there), nothing above the
  port; element resized → re-rendered at the new size; element removed → gone from the shot,
  surface-shot answers `no surface is presenting producer frames`; `surfacetest` on/off via the child
  hole; 5 warm-up + 2x40 add/remove cycles: fds 26 → 27 → 27 (one WebKit `timerfd` on first use,
  none per cycle), threads not growing; quit → gone, exit 0. Baseline protocol e2e (drive.py,
  close detach/hide, no-display init failure) still passes; drive.py's screenshot now succeeds.
- Window close/reopen: close-detach ends the child process, so per-attach leakage is bounded by
  process exit; the in-process churn is what the fd cycle test covers.

## Unverified / risks

- Real hardware: HiDPI / fractional scale (`dpr` ≠ 1: logical sizes are rounded ints, snapshot uses
  the integer scale factor), KWin, GPU GL renderer vs container (GSK may be cairo/llvmpipe there).
- WebKit transparent background with `hardware_acceleration_policy=NEVER` on the rig (works in the
  container).
- Window resize while surfaces open (only element resize + scroll exercised).
- Cost: GtkPicture upload of a w·h·4 texture per presented frame; fine for the pattern, unmeasured
  for 1080p60.

## Priority 2 / 3 - what they need (not built)

P2 real feeders:
1. A VIEW first: nothing declares a webcam/pwcapture/route preview hole today (Zig renderer + Go
   golden, recipe-first per DESIGN.md, P11 "previews load on press").
2. Cross-process transport into the shell, native (no Go data path): memfd ring + unix-socket fd
   passing (SCM_RIGHTS), names keyed by surface id like `surfacepub` (`$XDG_RUNTIME_DIR/rave-surface-
   <id>.sock`), control block mirroring `surfsrc` (want_w/h, write_seq, slot seq+pts, present_seq,
   drop_count). Consumer side = one more `frameslot` feeder thread in the shell (`put()` a GBytes over
   the mapped slot; release returns the slot). Producer = the native capture child (pwcapture C shim /
   Zig), never the Go runtime; drop-newest when no slot free, never blocks the capture thread.
3. `surfacepub` Linux publisher for the existing producers (testcard, vfx.surface) - legacy Go
   producers; port the publisher half to the native transport above rather than adding Go frame code.
4. `features.ui.shellHosting=visual` gate for `previewSurface` must accept Linux.

P3 DMA-BUF zero-copy: PipeWire DMA-BUF buffers (pwcapture already negotiates them) passed as fds
over the same socket; shell builds `GdkDmabufTextureBuilder` (GTK ≥ 4.14, dlsym'ed OPTIONAL: absent
→ mmap/memory path at runtime, never a failed probe); fourcc+modifier from the producer; release on
`GDestroyNotify`. Needs GL GSK renderer (`allowGpu`).

## Rig test (sus, after nightly + webkitgtk-6.0)

```sh
~/.cache/rave-mate/proc/rave-shell-* --probe     # ends "surfaces=gtk-memtex"
rave-mate ctl surface-test on                    # coloured hole on the current tab
rave-mate ctl screenshot /tmp/s.png              # hole visible, text over it, PNG matches window
# scroll the tab: hole tracks and clips at the pane edge, no lag/seam; open a modal over it
rave-mate ctl surface-test off; rave-mate ctl screenshot /tmp/s2.png   # gone, UI byte-identical look
```
HiDPI: repeat at 125 % / 200 % KDE scale; the hole must exactly fill its dashed border.
