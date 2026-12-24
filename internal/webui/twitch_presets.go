package webui

import (
	"errors"
	"slices"
	"strconv"
	"strings"

	"rave.page/mate/internal/config"
	"rave.page/mate/internal/i18n"
	"rave.page/mate/internal/twitch"
)

// A picker selection is a read-only preview. Only the explicit switch changes the
// automation target, and only the review form can publish a manual title.
func init() {
	onExact("settings-twpreset", func(u *UI, _ actMsg) { u.showTitlePicker() })
	onExact("tw-refresh", func(u *UI, _ actMsg) {
		if u.svc.Cfg != nil {
			u.svc.TitleAutomation.Configure(u.svc.Cfg.Features.Twitch)
		}
	})
	onExact("tw-pick", func(u *UI, m actMsg) {
		if idx, ok := u.titleIndex(m.Val); ok {
			u.selectTitle(idx)
		}
	})
	onPrefix("tw-auto:", func(u *UI, m actMsg) {
		idx, ok := u.titleIndex(m.arg("tw-auto:"))
		if !ok {
			return
		}
		target, broadcaster := idx, ""
		switch m.Val {
		case "false":
			if u.svc.Cfg.Features.Twitch.AutoTitleIndex() != idx {
				return
			}
			target = -1
		case "true":
			tw := u.svc.Twitch
			if tw != nil && tw.LocalSignedIn() && tw.LocalConnected() {
				broadcaster = tw.LocalSelf().ID
			}
		default:
			return
		}
		if !u.selectAutoTitle(target, broadcaster) {
			u.showTitlePicker()
			return
		}
		u.selectTitle(idx)
	})
	onPrefix("tw-apply:", func(u *UI, m actMsg) {
		if idx, ok := u.titleIndex(m.arg("tw-apply:")); ok {
			u.openModal(u.twitchApplyModal(idx))
		}
	})
	onExact("tw-apply-do", func(u *UI, m actMsg) { u.applyTitle(parseForm(m.Form)) })
	onExact("tw-preset-add", func(u *UI, _ actMsg) {
		if u.svc.Cfg != nil {
			u.editTitle(-1)
		}
	})
	onPrefix("tw-preset-edit:", func(u *UI, m actMsg) {
		if idx, ok := u.titleIndex(m.arg("tw-preset-edit:")); ok {
			u.editTitle(idx)
		}
	})
	onExact("tw-preview", func(u *UI, m actMsg) { u.previewTitle(parseForm(m.Form), m.Val) })
	onExact("tw-preset-save", func(u *UI, m actMsg) { u.saveTitle(parseForm(m.Form)) })
	onPrefix("tw-preset-del:", func(u *UI, m actMsg) {
		if idx, ok := u.titleIndex(m.arg("tw-preset-del:")); ok {
			p := u.svc.Cfg.Features.Twitch.Presets[idx]
			u.openModal(dlgChoiceHTML(dlgChoiceSt{
				Title:  i18n.T("twitch.preset.remove", i18n.A{"name": p.Name}),
				HasMsg: true, Msg: i18n.T("twitch.preset.removeNote"),
				Btns: []uiBtn{
					nbtn(i18n.T("common.delete"), "destructive", "tw-delete:"+strconv.Itoa(idx), ""),
					nbtn(i18n.T("common.cancel"), "outline", "modal-close", ""),
				},
			}))
		}
	})
	onPrefix("tw-delete:", func(u *UI, m actMsg) {
		if idx, ok := u.titleIndex(m.arg("tw-delete:")); ok {
			f := u.titleConfig()
			if f.AutoTitleIndex() == idx {
				f.SelectAutoTitle(-1)
			}
			f.Presets = slices.Delete(f.Presets, idx, idx+1)
			if u.saveTitleConfig(f) {
				u.closeModal()
				u.selectTitle(f.AutoTitleIndex())
			}
		}
	})
}

func (u *UI) selectAutoTitle(idx int, broadcaster string) bool {
	f := u.titleConfig()
	if idx == -1 {
		f.SelectAutoTitle(-1)
	} else {
		if idx < 0 || idx >= len(f.Presets) {
			return false
		}
		if !f.Enabled || broadcaster == "" {
			u.toast(i18n.T("twitch.preset.connect"))
			return false
		}
		// A future slot is allowed. A missing custom value or invalid template is not.
		if err := titleTemplateError(f.Presets[idx], true); err != nil {
			u.toast(titleError(err))
			return false
		}
		if !f.SelectAutoTitle(idx, broadcaster) {
			return false
		}
	}
	return u.saveTitleConfig(f)
}

func (u *UI) titleIndex(raw string) (int, bool) {
	idx, err := strconv.Atoi(raw)
	return idx, err == nil && u.svc.Cfg != nil && idx >= 0 && idx < len(u.svc.Cfg.Features.Twitch.Presets)
}

// Never modify a shared Vars map. A save replaces the entire edited preset.
func (u *UI) titleConfig() config.TwitchFeature {
	f := u.svc.Cfg.Features.Twitch
	f.Presets = slices.Clone(f.Presets)
	return f
}

// Publish the new in-memory selection only after it has persisted.
func (u *UI) saveTitleConfig(f config.TwitchFeature) bool {
	cfgSaveMu.Lock()
	defer cfgSaveMu.Unlock()
	cfg := *u.svc.Cfg
	cfg.Features.Twitch = f
	if err := cfg.Save(); err != nil {
		u.toast(i18n.T("library.toast.saveFailed") + err.Error())
		return false
	}
	u.svc.Cfg.Features.Twitch = f
	u.svc.TitleAutomation.Configure(f)
	return true
}

func (u *UI) selectTitle(idx int) {
	u.twMu.Lock()
	u.twChoice = idx + 1
	u.twMu.Unlock()
	u.showTitlePicker()
}

func (u *UI) showTitlePicker() {
	if u.svc.Cfg == nil {
		return
	}
	h := twitchPresetsHTML(u.twPresetsState())
	if u.activeTab() == "settings" {
		u.patchMain() // refresh the count on the Settings button too
		u.openModal(modal(i18n.T("twitch.label.titlePresets"), h, ""))
		return
	}
	u.eval("window.__patch('twitch-presets'," + jsQuote(h) + ")")
}

// twLiveTitle detaches the live preview from config edits and never stores a resolved slot.
type twLiveTitle struct {
	preset   config.TitlePreset
	autoName string
}

func (u *UI) twPresetsState() twPresetsState {
	f := &u.svc.Cfg.Features.Twitch
	st := twPresetsState{Empty: i18n.T("twitch.preset.empty"), Add: i18n.T("twitch.label.addPreset")}
	u.twMu.Lock()
	defer u.twMu.Unlock()
	u.twLiveTitle = nil
	if len(f.Presets) == 0 {
		return st
	}
	armed := f.AutoTitleIndex()
	idx := u.twChoice - 1
	if idx < 0 || idx >= len(f.Presets) {
		idx = max(0, armed)
	}
	options := make([]ssOpt, 0, len(f.Presets))
	for i, p := range f.Presets {
		opt := ssOpt{Val: strconv.Itoa(i), Label: p.Name, Sub: p.Template}
		if i == armed {
			opt.Badge = i18n.T("twitch.preset.auto")
		}
		options = append(options, opt)
	}
	id := strconv.Itoa(idx)
	st.Picker = resolveSmartSelect("tw-pick", "tw-pick", id, func() []ssOpt { return options })
	st.Picker.Label = i18n.T("twitch.preset.select")
	st.Auto = newToggle(i18n.T("twitch.preset.toggle"), "tw-auto:"+id, idx == armed)
	st.Hint = i18n.T("twitch.preset.hint")
	st.Chips = []uiBtn{
		nbtn(i18n.T("twitch.preset.review"), "outline", "tw-apply:"+id, ""),
		nbtn(i18n.T("twitch.label.edit"), "outline", "tw-preset-edit:"+id, ""),
		nbtn(i18n.T("common.delete"), "ghost", "tw-preset-del:"+id, ""),
	}
	live := &twLiveTitle{preset: f.Presets[idx]}
	if armed >= 0 {
		live.autoName = f.Presets[armed].Name
	}
	u.twLiveTitle = live
	u.fillTitlePreview(&st, live)
	return st
}

func (u *UI) fillTitlePreview(st *twPresetsState, live *twLiveTitle) {
	st.setTitlePreview(u.svc.TitleAutomation.Preview(live.preset))
	if live.autoName != "" {
		status := u.svc.TitleAutomation.Status()
		if status == "" {
			status = "waiting"
		}
		if u.svc.Twitch == nil || !u.svc.Twitch.LocalSignedIn() {
			status = "local_required"
		}
		st.Status = i18n.T("twitch.preset.active", i18n.A{"name": live.autoName, "state": i18n.T("twitch.preset." + status)})
	}
}

// Use the existing tick and patch just the preview, never a filter, picker or form.
func (u *UI) tickTwitchTitle() {
	u.twMu.Lock()
	live := u.twLiveTitle
	u.twMu.Unlock()
	if live == nil {
		return
	}
	st := twPresetsState{Fragment: "preview"}
	u.fillTitlePreview(&st, live)
	h := twitchPresetsHTML(st)
	u.twMu.Lock()
	defer u.twMu.Unlock()
	if u.twLiveTitle == live {
		var js strings.Builder
		u.tickPatch(&js, "tw-preview", h)
		u.flushTick(&js)
	}
}

func (st *twPresetsState) setTitlePreview(v twitch.TitlePreview) {
	st.Heading = i18n.T("twitch.preset.preview")
	if v.Source != "" {
		slot := "current"
		if v.Upcoming {
			slot = "next"
		}
		st.Heading += " · " + i18n.T("twitch.preset."+slot) + " · " + i18n.T("twitch.preset."+v.Source)
	}
	st.Preview = v.Title
	if v.Err != nil {
		st.Preview = titleError(v.Err)
		if errors.Is(v.Err, twitch.ErrMissingVar) {
			var missing []string
			for _, key := range twitch.TemplateVars(v.Preset.Template) {
				if strings.TrimSpace(v.Preset.Vars[key]) == "" {
					missing = append(missing, "{"+key+"}")
				}
			}
			st.Preview += " " + strings.Join(missing, ", ")
		}
	}
}

func titleError(err error) string {
	switch {
	case errors.Is(err, twitch.ErrMissingVar):
		return i18n.T("twitch.preset.missing")
	case errors.Is(err, twitch.ErrTitleTooLong):
		return i18n.T("twitch.preset.long")
	default:
		return i18n.T("twitch.preset.invalid")
	}
}

func titleTemplateError(p config.TitlePreset, automatic bool) error {
	// A manual template can leave custom fields for the review step. Automated
	// templates require defaults for every field that does not come from Setcue.
	p.Vars = titleFormVars(p, nil, false)
	for _, key := range twitch.TemplateVars(p.Template) {
		if twitch.BookingVar(key) || (!automatic && p.Vars[key] == "") {
			p.Vars[key] = "x"
		}
	}
	_, err := twitch.ValidateTitle(p)
	return err
}

func titleFormVars(p config.TitlePreset, form map[string]string, manual bool) map[string]string {
	vals := make(map[string]string)
	for _, key := range twitch.TemplateVars(p.Template) {
		if !manual && twitch.BookingVar(key) {
			continue
		}
		value, ok := form["var."+key]
		if !ok && !manual {
			value = p.Vars[key]
		}
		vals[key] = strings.TrimSpace(value)
	}
	return vals
}

func titleFields(p config.TitlePreset, manual bool) []uiField {
	var fields []uiField
	for _, key := range twitch.TemplateVars(p.Template) {
		if manual || !twitch.BookingVar(key) {
			fields = append(fields, newField("{"+key+"}", "var."+key, p.Vars[key], "text"))
		}
	}
	return fields
}

// The tray, Settings and Twitch all enter this review before an explicit apply.
func (u *UI) twitchApplyModal(idx int) string {
	if u.svc.Cfg == nil || idx < 0 || idx >= len(u.svc.Cfg.Features.Twitch.Presets) {
		return ""
	}
	v := u.svc.TitleAutomation.Preview(u.svc.Cfg.Features.Twitch.Presets[idx])
	st := twPresetsState{FormAct: "tw-apply-do", Idx: strconv.Itoa(idx), Hint: i18n.T("twitch.preset.manual"),
		Submit: i18n.T("twitch.preset.publish")}
	st.Fields = append(titleFields(v.Preset, true), newField(i18n.T("twitch.label.categoryPlaceholder"), "game", v.Preset.GameName, "text"))
	st.setTitlePreview(v)
	if u.svc.Twitch == nil || !u.svc.Twitch.SignedIn() {
		st.Hint += " " + i18n.T("twitch.status.signInHint")
	}
	return modal(i18n.T("twitch.preset.reviewName", i18n.A{"name": v.Preset.Name}), twitchPresetsHTML(st), "")
}

func (u *UI) editTitle(idx int) {
	p := config.TitlePreset{Name: i18n.T("twitch.preset.starter"), Template: "Live at {event} | {start} {zone}"}
	st := twPresetsState{FormAct: "tw-preset-save", Idx: strconv.Itoa(idx), Hint: i18n.T("twitch.preset.vars"), Submit: i18n.T("twitch.preset.save")}
	title := i18n.T("twitch.preset.create")
	if idx >= 0 {
		f := &u.svc.Cfg.Features.Twitch
		p = f.Presets[idx]
		title = i18n.T("twitch.label.editPreset")
		if f.AutoTitleIndex() == idx {
			st.Hint += " " + i18n.T("twitch.preset.pause")
		}
	}
	st.Fields = []uiField{
		newField(i18n.T("twitch.label.name"), "name", p.Name, "text"),
		newField(i18n.T("twitch.label.template"), "template", p.Template, "text"),
		newField(i18n.T("twitch.label.categoryPlaceholder"), "game", p.GameName, "text"),
	}
	st.Defaults = titleFields(p, false)
	st.setTitlePreview(u.svc.TitleAutomation.Preview(p))
	u.openModal(modal(title, twitchPresetsHTML(st), ""))
}

func (u *UI) titleDraft(form map[string]string, manual bool) (int, config.TitlePreset, bool) {
	var p config.TitlePreset
	idx, ok := u.titleIndex(form["__idx"])
	if ok {
		p = u.svc.Cfg.Features.Twitch.Presets[idx]
	} else if u.svc.Cfg == nil || manual || form["__idx"] != "-1" {
		return 0, p, false
	}
	if !manual {
		p.Name = strings.TrimSpace(form["name"])
		p.Template = strings.TrimSpace(form["template"])
	}
	p.GameName = strings.TrimSpace(form["game"])
	p.Vars = titleFormVars(p, form, manual)
	return idx, p, true
}

func (u *UI) previewTitle(form map[string]string, changed string) {
	manual := form["__action"] == "tw-apply-do"
	_, p, ok := u.titleDraft(form, manual)
	if !ok {
		return
	}
	st := twPresetsState{Fragment: "preview"}
	if manual {
		title, err := twitch.ValidateTitle(p)
		st.setTitlePreview(twitch.TitlePreview{Preset: p, Title: title, Err: err})
	} else {
		st.setTitlePreview(u.svc.TitleAutomation.Preview(p))
		if changed == "template" {
			fields := twPresetsState{Fragment: "defaults", Defaults: titleFields(p, false)}
			u.eval("window.__patch('tw-defaults'," + jsQuote(twitchPresetsHTML(fields)) + ")")
		}
	}
	u.eval("window.__patch('tw-draft'," + jsQuote(twitchPresetsHTML(st)) + ")")
}

func (u *UI) saveTitle(form map[string]string) {
	idx, p, ok := u.titleDraft(form, false)
	if !ok {
		return
	}
	if p.Name == "" {
		u.toast(i18n.T("twitch.preset.needName"))
		return
	}
	if err := titleTemplateError(p, false); err != nil {
		u.toast(titleError(err))
		return
	}
	f := u.titleConfig()
	if idx < 0 {
		idx = len(f.Presets)
		f.Presets = append(f.Presets, p)
	} else {
		if f.AutoTitleIndex() == idx {
			f.SelectAutoTitle(-1)
		}
		f.Presets[idx] = p
	}
	if u.saveTitleConfig(f) {
		u.closeModal()
		u.selectTitle(idx)
	}
}

func (u *UI) applyTitle(form map[string]string) {
	_, p, ok := u.titleDraft(form, true)
	if !ok {
		return
	}
	if _, err := twitch.ValidateTitle(p); err != nil {
		u.toast(titleError(err))
		return
	}
	if u.svc.Twitch == nil || !u.svc.Twitch.SignedIn() {
		u.toast(i18n.T("twitch.status.signInHint"))
		return
	}
	u.closeModal()
	u.toast(i18n.T("twitch.toast.updatingTitle"))
	u.bg(func() {
		ctx, cancel := u.actx()
		defer cancel()
		if err := u.svc.Twitch.ApplyTitlePreset(ctx, p); err != nil {
			u.toast(i18n.T("twitch.preset.failed"))
		} else {
			u.toast(i18n.T("twitch.toast.titleUpdated"))
		}
	})
}
