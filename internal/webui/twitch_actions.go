package webui

import (
	"strings"

	"rave.page/mate/internal/i18n"
	"rave.page/mate/internal/twitch"
)

// Twitch tab actions: title-preset apply/manage dialogs + per-message moderation. All namespaced
// tw-*. Chat send + OBS stream/rec reuse the already-wired twitch-send / obs-stream: / obs-record:.

func init() {

	// ── per-message moderation ──
	onExact("tw-mod", func(u *UI, m actMsg) {
		parts := strings.SplitN(m.Val, "|", 3)
		mid, uid, name := "", "", ""
		if len(parts) > 0 {
			mid = parts[0]
		}
		if len(parts) > 1 {
			uid = parts[1]
		}
		if len(parts) > 2 {
			name = parts[2]
		}
		u.openModal(twitchModModal(mid, uid, name))
	})
	onExact("tw-mod-do", func(u *UI, m actMsg) {
		if u.svc.Twitch == nil {
			u.closeModal()
			return
		}
		action, arg, _ := strings.Cut(m.Val, "|")
		var cmd twitch.ModerateCmd
		switch action {
		case "delete":
			cmd = twitch.ModerateCmd{Action: "delete", MessageID: arg}
		case "timeout":
			cmd = twitch.ModerateCmd{Action: "timeout", UserID: arg, Duration: 600, Reason: "timeout"}
		case "ban":
			cmd = twitch.ModerateCmd{Action: "ban", UserID: arg, Reason: "banned"}
		default:
			u.closeModal()
			return
		}
		u.closeModal()
		u.toast(i18n.T("twitch.toast.applyingMod"))
		u.bg(func() {
			ctx, cancel := u.actx()
			defer cancel()
			if err := u.svc.Twitch.Moderate(ctx, cmd); err != nil {
				u.logErr("twitch moderate", err)
				u.toast(i18n.T("twitch.toast.modFailed") + err.Error())
			} else {
				u.toast(i18n.T("twitch.toast.done"))
			}
		})
	})

	// ~1 Hz feed tail-follow + OBS cockpit/viewer refresh while the tab is showing.
	onLiveTick("twitch", func(u *UI) {
		u.tickTwitchTitle()
		u.eval("var lv=document.getElementById('twitch-feed');if(lv){var ab=lv.scrollHeight-lv.scrollTop-lv.clientHeight<40;lv.innerHTML=" +
			jsQuote(u.twitchFeedHTML()) + ";if(ab)lv.scrollTop=lv.scrollHeight;}")
		if u.svc.OBSControl != nil {
			u.eval("window.__patch('twitch-obs'," + jsQuote(u.twitchObsHTML()) + ")")
		}
	})
}

// twitchModModal: delete / timeout / ban a chat message's author.
func twitchModModal(messageID, userID, name string) string {
	var body strings.Builder
	body.WriteString(`<p class=tw-hint>` + i18n.T("twitch.label.moderateUser", i18n.A{"name": htmlEscape(name)}) + `</p><div class=tw-modacts>`)
	if messageID != "" {
		body.WriteString(btn(i18n.T("twitch.label.deleteMessage"), "warn", "tw-mod-do", "delete|"+messageID))
	}
	if userID != "" {
		body.WriteString(btn(i18n.T("twitch.label.timeout10"), "outline", "tw-mod-do", "timeout|"+userID))
		body.WriteString(btn(i18n.T("twitch.label.banUser"), "destructive", "tw-mod-do", "ban|"+userID))
	}
	body.WriteString(`</div>`)
	return modal(i18n.T("twitch.label.moderation"), body.String(), "")
}
