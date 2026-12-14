package tray

// node is one entry of a built menu, flattened parents-before-children. IDs are per build, 1-based;
// Parent 0 = top level. Wire form of the Linux tray host (lintray.zig Item).
type node struct {
	ID       int    `json:"id"`
	Parent   int    `json:"parent,omitempty"`
	Label    string `json:"label,omitempty"`
	Sep      bool   `json:"sep,omitempty"`
	Toggle   int    `json:"toggle,omitempty"` // 0 none, 1 unchecked, 2 checked
	Disabled bool   `json:"disabled,omitempty"`
	sub      bool   // has children (submenu)
}

// maxNodes bounds one menu (the Linux host refuses more than 256 items).
const maxNodes = 200

// build renders the whole menu: Open, the contextual Items, the update block, Quit. A nil callback
// omits its item, so the menu never offers an action that does nothing. actions maps a node id to
// its callback.
func build(opt Options) (nodes []node, actions map[int]func()) {
	actions = map[int]func(){}
	add := func(n node, fn func()) int {
		if len(nodes) >= maxNodes {
			return 0
		}
		n.ID = len(nodes) + 1
		nodes = append(nodes, n)
		if fn != nil {
			actions[n.ID] = fn
		}
		return n.ID
	}
	sep := func() {
		if len(nodes) > 0 && !nodes[len(nodes)-1].Sep {
			add(node{Sep: true}, nil)
		}
	}
	var walk func(parent int, items []Item, depth int)
	walk = func(parent int, items []Item, depth int) {
		for _, it := range items {
			switch {
			case it.Separator:
				add(node{Parent: parent, Sep: true}, nil)
			case len(it.Children) > 0 && depth < 2:
				if id := add(node{Parent: parent, Label: it.Label, Disabled: it.Disabled, sub: true}, nil); id != 0 {
					walk(id, it.Children, depth+1)
				}
			case it.Label != "":
				n := node{Parent: parent, Label: it.Label, Disabled: it.Disabled || it.OnClick == nil}
				if it.Checkable {
					n.Toggle = 1
					if it.Checked {
						n.Toggle = 2
					}
				}
				add(n, it.OnClick)
			}
		}
	}

	if opt.OnShow != nil {
		add(node{Label: or(opt.OpenLabel, "Open rave-mate")}, opt.OnShow)
	}
	if opt.Items != nil {
		if items := opt.Items(); len(items) > 0 {
			sep()
			walk(0, items, 0)
		}
	}
	if opt.UpdateLabel != nil && opt.OnUpdate != nil {
		if l := opt.UpdateLabel(); l != "" {
			sep()
			add(node{Label: l}, opt.OnUpdate)
		}
	}
	if opt.OnCheckUpdates != nil {
		sep()
		add(node{Label: or(opt.CheckLabel, "Check for updates")}, opt.OnCheckUpdates)
	}
	if opt.OnQuit != nil {
		sep()
		add(node{Label: or(opt.QuitLabel, "Quit")}, opt.OnQuit)
	}
	return nodes, actions
}

func or(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
