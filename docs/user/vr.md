# VR

Needs SteamVR (OpenVR) and a build with the `vr` feature (`openvr_api.dll` beside the exe -
release builds ship it).

**rave-mate never starts SteamVR.** With no headset connected, VR stays idle and logs
`no HMD present` (re-checked once a minute) - so leaving VR overlays enabled on a machine that has
SteamVR installed but no HMD costs nothing and can't pop SteamVR open. With a headset connected it
still waits for SteamVR: start SteamVR and rave-mate attaches within ~5s. "Start automatically with
SteamVR" is the reverse direction (SteamVR launching rave-mate) and is off by default.

## Headset overlays

In-headset panels rendered by rave-mate: Twitch chat, alerts, now-playing, wrist quick-action
buttons, OBS status. Content can come from THIS instance or a paired one (DJ PC data shown in
the VR PC's headset). Layouts are editable in VR (summon the editor by holding A/X - default
binding) and can bind per VRChat world (auto-apply on world join). Overlays can optionally run
in an isolated subprocess so a GPU/driver fault never kills the app.

## Keybinds

SteamVR input bindings (proper IVRInput actions - rebindable in the SteamVR binding UI) + MIDI
keybinds dispatch app actions: STT push-to-talk, OBS mic toggle, overlay summon, app-group
launch, etc. "Learn MIDI" captures your controller's next press. For OBS push-to-talk / push-to-mute on a
pedal or pad (no VR required) use the MIDI tab instead - see
[DJ sources → Push-to-talk](dj-sources.md#push-to-talk-with-a-sustain-pedal-obs).

## Motion studio

Record VR motion takes (HMD/controllers/trackers), preview on a skeleton, export as Unity
`.anim` clips straight into your avatar project (the Unity plugin lists takes and previews them
on your real model). Avatar preview + video render support **VRM and binary FBX** (textured,
smooth-shaded; embedded or sibling-file textures). ASCII FBX: re-export as binary.

## VTuber / VMC

Live VMC output (UDP 39539) carries device transforms to VTuber apps. VRM avatars can be synced
between paired instances.

## VRChat camera OSC

Dolly/camera path presets + control via VRChat's OSC interface, camera-path files managed by
VRC tools (backup/restore per world). The Motion and VRChat tabs share an interactive 3D
path preview - drag to orbit, scroll to zoom, speed-coloured segments; **Play path** flies
the preview camera along the path first-person at its recorded per-segment timing.

## Perf telemetry

VR frame-timing telemetry is collected locally and shared over the peer link - watch the
headset PC's reprojection from the stream PC (`ctl vrperf` too).

## Caveats

- OpenVR only (not OpenXR-native); SteamVR must be running.
- The VR surface moves fast - expect alpha-channel rough edges; report issues with `ctl logs`.
