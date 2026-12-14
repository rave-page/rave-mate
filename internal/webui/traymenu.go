package webui

import (
	"context"
	"time"

	"rave.page/mate/internal/i18n"
	"rave.page/mate/internal/tray"
	"rave.page/mate/internal/ui"
	"rave.page/mate/internal/webcam"
)

// trayActionTimeout bounds one tray-triggered backend call (Twitch title).
const trayActionTimeout = 20 * time.Second

// TrayItems builds the tray menu's contextual controls from live state - consulted on every menu
// build, so each entry reflects what is true now and only actionable entries appear (P2):
//   - this instance's webcam: tick = capturing; untick releases the device for other apps
//   - video source sharing with paired instances (media link)
//   - Twitch title presets (applied with their last-used variables)
//
// notify reports an action's outcome (the window may be closed); nil = silent. Shared by the
// Windows tray (webui.startTray) and the Linux service tray (app).
func TrayItems(svc ui.Services, notify func(title, body string)) []tray.Item {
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

	if f.Peers.Enabled {
		items = append(items, tray.Item{Label: i18n.T("tray.shareVideo"), Checkable: true, Checked: f.MediaLink.ShareVideo,
			OnClick: func() {
				f.MediaLink.ShareVideo = !f.MediaLink.ShareVideo
				if err := svc.Cfg.Save(); err != nil {
					notify(i18n.T("tray.shareVideo"), err.Error())
				}
			}})
	}

	if f.Twitch.Enabled && svc.Twitch != nil && len(f.Twitch.Presets) > 0 {
		sub := tray.Item{Label: i18n.T("tray.twitchTitle")}
		for _, p := range f.Twitch.Presets {
			preset := p // copy: the apply runs off-thread, the slice may be edited meanwhile
			sub.Children = append(sub.Children, tray.Item{Label: preset.Name, OnClick: func() {
				ctx, cancel := context.WithTimeout(context.Background(), trayActionTimeout)
				defer cancel()
				if err := svc.Twitch.ApplyTitlePreset(ctx, preset); err != nil {
					notify(i18n.T("twitch.toast.titleUpdateFailed"), err.Error())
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
