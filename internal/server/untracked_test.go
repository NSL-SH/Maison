package server

import (
	"testing"

	"github.com/yundera/maison/internal/apps"
)

func TestMarkDashboardFlagsSelfAndItsProject(t *testing.T) {
	list := []apps.Untracked{
		{ID: "aaaaaaaaaaaa", Project: "maison"},
		{ID: "bbbbbbbbbbbb", Project: "maison"},
		{ID: "cccccccccccc", Project: "other"},
		{ID: "dddddddddddd"},
	}
	markDashboard(list, "aaaaaaaaaaaa0123456789")
	want := []bool{true, true, false, false}
	for i, w := range want {
		if list[i].Dashboard != w {
			t.Fatalf("%s: dashboard=%v, want %v", list[i].ID, list[i].Dashboard, w)
		}
	}

	// A standalone self (no project) flags itself only, never every project-less one.
	list = []apps.Untracked{{ID: "aaaaaaaaaaaa"}, {ID: "dddddddddddd"}}
	markDashboard(list, "aaaaaaaaaaaa0123")
	if !list[0].Dashboard || list[1].Dashboard {
		t.Fatalf("got %+v", list)
	}
	markDashboard(list[1:], "")
	if list[1].Dashboard {
		t.Fatal("outside a container nothing is flagged")
	}
}
