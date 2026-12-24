package webui

import (
	"context"
	"time"

	"rave.page/mate/internal/i18n"
	"rave.page/mate/internal/medialink"
	"rave.page/mate/internal/tray"
	"rave.page/mate/internal/twitch"
	"rave.page/mate/internal/ui"
	"rave.page/mate/internal/webcam"
)

// trayActionTimeout bounds one tray-triggered backend call (Twitch title).
const trayActionTimeout = 20 * time.Second

// TrayItems builds the tray menu's contextual controls from live state - consulted on every menu
// build, so each entry reflects what is true now and only actionable entries appear (P2):
//   - this instance's webcam: tick = capturing; untick releases the device for other apps
//   - each capture source offered to paired instances: untick = refuse it + end its running route
//   - Twitch title presets: one with {variables} opens the window on its apply dialog
//     (editPreset) so the values can be edited; one without is applied directly
//
// notify reports an action's outcome (the window may be closed); nil = silent. Shared by the
// Windows tray (webui.startTray) and the Linux service tray (app).
func TrayItems(svc ui.Services, notify func(title, body string), editPreset func(idx int)) []tray.Item {
	if svc.Cfg == nil {
		return nil
	}
	if notify == nil {
		notify = func(string, string) {}
	}
	f := &svc.Cfg.Features
	var items []tray.Item

	if f.Webcam.Enabled && svc.Webcam != nil {
		for _, in := range svc.Webcam.Instances() {
			if !in.Local {
				continue
			}
			label := i18n.T("tray.webcam")
			if in.Device != "" {
				label = i18n.T("tray.webcamDevice", i18n.A{"device": in.Device})
			}
			id, dev, running := in.ID, in.Device, in.Running
			items = append(items, tray.Item{Label: label, Checkable: true, Checked: running,
				Disabled: !running && dev == "", // nothing selected to start
				OnClick: func() {
					cmd := webcam.Cmd{Target: id, Action: webcam.ActStart, Device: dev}
					if running {
						cmd = webcam.Cmd{Target: id, Action: webcam.ActStop}
					}
					if err := svc.Webcam.Command(cmd); err != nil {
						notify(label, err.Error())
						return
					}
					waitCam(svc.Webcam, id, !running)
				}})
		}
	}

	// One switch per capture source this machine offers to paired instances (screen/app captures,
	// Spout senders). The camera has its own item above: its switch also releases the device.
	if f.Peers.Enabled && svc.Media != nil {
		for _, src := range svc.Media.LocalSources() {
			if src.ID == webcam.SourceID {
				continue
			}
			id := src.ID
			items = append(items, tray.Item{Label: i18n.T("tray.source", i18n.A{"name": src.Name}),
				Checkable: true, Checked: !src.Disabled,
				OnClick: func() {
					f.MediaLink.SetSourceDisabled(id, !f.MediaLink.SourceDisabled(id))
					svc.Media.SetDisabledSources(f.MediaLink.DisabledSources)
					if err := svc.Cfg.Save(); err != nil {
						notify(i18n.T("tray.source", i18n.A{"name": id}), err.Error())
					}
					waitSource(svc.Media, id, f.MediaLink.SourceDisabled(id))
				}})
		}
	}

	if f.Twitch.Enabled && svc.Twitch != nil && len(f.Twitch.Presets) > 0 {
		sub := tray.Item{Label: i18n.T("tray.twitchTitle")}
		for i, p := range f.Twitch.Presets {
			idx, preset := i, p // copy: the apply runs off-thread, the slice may be edited meanwhile
			sub.Children = append(sub.Children, tray.Item{Label: preset.Name, OnClick: func() {
				// A template with {variables} needs their values checked first: open the window
				// on the preset's apply dialog instead of sending last time's values blind.
				if len(twitch.TemplateVars(preset.Template)) > 0 {
					if editPreset != nil {
						editPreset(idx)
					} else {
						notify(i18n.T("tray.twitchTitle"), i18n.T("twitch.preset.openApp"))
					}
					return
				}
				if _, err := twitch.ValidateTitle(preset); err != nil {
					notify(i18n.T("tray.twitchTitle"), titleError(err))
					return
				}
				ctx, cancel := context.WithTimeout(context.Background(), trayActionTimeout)
				defer cancel()
				if err := svc.Twitch.ApplyTitlePreset(ctx, preset); err != nil {
					notify(i18n.T("tray.twitchTitle"), i18n.T("twitch.preset.failed"))
					return
				}
				notify(i18n.T("twitch.toast.titleUpdated"), preset.Name)
			}})
		}
		items = append(items, sub)
	}
	return items
}

// waitCam waits (bounded) for the local camera to reach the commanded state, so the menu pushed
// right after the click shows it: the command is asynchronous on the camera's own bus.
func waitCam(w webcam.CamControl, id string, want bool) {
	for i := 0; i < 30; i++ {
		for _, in := range w.Instances() {
			if in.ID == id && in.Running == want {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// ShowTwitchPreset raises + focuses the window on the Twitch tab with preset idx's apply dialog
// open (variables + category editable, then Set title). User-initiated: tray menu.
func (u *UI) ShowTwitchPreset(idx int) {
	if u.svc.Cfg == nil || u.svc.Twitch == nil {
		return
	}
	u.Show()
	u.setTab("twitch")
	if h := u.twitchApplyModal(idx); h != "" {
		u.openModal(h)
	}
}

// waitSource waits (bounded) for the media plane to report source id in the commanded state (the
// media child mirrors its sources back at ~1 Hz).
func waitSource(m interface{ LocalSources() []medialink.SourceDesc }, id string, disabled bool) {
	for i := 0; i < 25; i++ {
		for _, s := range m.LocalSources() {
			if s.ID == id && s.Disabled == disabled {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
}
