package tray

import (
	"encoding/json"
	"testing"
)

func TestBuildOrderTogglesSubmenus(t *testing.T) {
	var hit string
	mark := func(s string) func() { return func() { hit = s } }
	nodes, actions := build(Options{
		OnShow: mark("show"), OnQuit: mark("quit"),
		UpdateLabel: func() string { return "" }, OnUpdate: mark("update"),
		Items: func() []Item {
			return []Item{
				{Label: "Webcam", Checkable: true, Checked: true, OnClick: mark("cam")},
				{Label: "Share", Checkable: true, OnClick: mark("share")},
				{Label: "Twitch", Children: []Item{{Label: "A", OnClick: mark("a")}, {Label: "dead"}}},
			}
		},
	})
	raw, _ := json.Marshal(nodes)
	want := `[{"id":1,"label":"Open rave-mate"},{"id":2,"sep":true},` +
		`{"id":3,"label":"Webcam","toggle":2},{"id":4,"label":"Share","toggle":1},` +
		`{"id":5,"label":"Twitch"},{"id":6,"parent":5,"label":"A"},{"id":7,"parent":5,"label":"dead","disabled":true},` +
		`{"id":8,"sep":true},{"id":9,"label":"Quit"}]`
	if string(raw) != want {
		t.Fatalf("menu\n got %s\nwant %s", raw, want)
	}
	if !nodes[4].sub {
		t.Fatal("Twitch not marked as submenu")
	}
	for id, name := range map[int]string{1: "show", 3: "cam", 4: "share", 6: "a", 9: "quit"} {
		actions[id]()
		if hit != name {
			t.Fatalf("id %d ran %q, want %q", id, hit, name)
		}
	}
	if _, ok := actions[7]; ok {
		t.Fatal("item without OnClick got an action")
	}
}

func TestBuildNoQuitWithoutCallback(t *testing.T) {
	nodes, _ := build(Options{OnShow: func() {}})
	if len(nodes) != 1 || nodes[0].Label != "Open rave-mate" {
		t.Fatalf("got %+v", nodes)
	}
}

func TestBuildBounded(t *testing.T) {
	items := make([]Item, 500)
	for i := range items {
		items[i] = Item{Label: "x", OnClick: func() {}}
	}
	nodes, _ := build(Options{Items: func() []Item { return items }})
	if len(nodes) > maxNodes {
		t.Fatalf("%d nodes > cap %d", len(nodes), maxNodes)
	}
}
