package audit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

type doc struct {
	Enabled bool              `json:"enabled"`
	Hour    int               `json:"hour"`
	Engines map[string]engine `json:"engines,omitempty"`
}

type engine struct {
	Enabled  *bool  `json:"enabled,omitempty"`
	Password string `json:"password,omitempty"`
	Keep     int    `json:"keep,omitempty"`
}

func TestDiff(t *testing.T) {
	yes, no := true, false
	before := doc{Enabled: true, Hour: 3, Engines: map[string]engine{
		"kopia": {Enabled: &yes, Password: "old", Keep: 2},
		"local": {Enabled: &yes},
	}}
	after := doc{Enabled: true, Hour: 3, Engines: map[string]engine{
		"kopia": {Enabled: &no, Password: "new", Keep: 2},
		"local": {Enabled: &no},
	}}
	got, err := Diff(before, after)
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{
		{Field: "engines.kopia.enabled", Before: true, After: false},
		{Field: "engines.kopia.password", Before: Redacted, After: Redacted},
		{Field: "engines.local.enabled", Before: true, After: false},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("Diff =\n %v\nwant\n %v", got, want)
	}
	if s := Summary(got); s != `engines.kopia.enabled true→false, engines.kopia.password "(redacted)"→"(redacted)", engines.local.enabled true→false` {
		t.Errorf("Summary = %s", s)
	}
}

func TestDiffAddedAndRemoved(t *testing.T) {
	// A new entry is one change carrying its whole value, secrets redacted inside it.
	got, _ := Diff(doc{Hour: 3}, doc{Hour: 3, Engines: map[string]engine{"kopia": {Keep: 5, Password: "p"}}})
	if fmt.Sprint(got) != fmt.Sprint([]Change{{Field: "engines", Before: nil,
		After: map[string]any{"kopia": map[string]any{"keep": float64(5), "password": Redacted}}}}) {
		t.Errorf("added: %+v", got)
	}
	got, _ = Diff(doc{Hour: 3}, doc{Hour: 3})
	if len(got) != 0 {
		t.Errorf("identical: %+v", got)
	}
}

// The chris.nsl.sh switch-off, as holyhorse's backup.json recorded it: kopia's
// `enabled` went from unset (inherit) to false, and a local entry appeared switched
// off. Unset and false are different settings and both must show.
func TestDiffUnsetToFalseIsAChange(t *testing.T) {
	no := false
	before := doc{Engines: map[string]engine{"kopia": {Keep: 0}}}
	after := doc{Engines: map[string]engine{"kopia": {Enabled: &no}, "local": {Enabled: &no}}}
	got, err := Diff(before, after)
	if err != nil {
		t.Fatal(err)
	}
	want := []Change{
		{Field: "engines.kopia.enabled", Before: nil, After: false},
		{Field: "engines.local", Before: nil, After: map[string]any{"enabled": false}},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("Diff =\n %v\nwant\n %v", got, want)
	}
}

func TestSecretField(t *testing.T) {
	for path, want := range map[string]bool{
		"smtp.password": true, "engines.kopia.secret_ref": true, "api_key": true, "key": true,
		"keep.daily": false, "engines.kopia.keep": false, "monkey": false, "enabled": false,
	} {
		if got := secretField(path); got != want {
			t.Errorf("secretField(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestAppendReadRotate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "audit.jsonl")
	l := Open(path)
	l.maxBytes = 300
	l.keep = 2
	for i := 0; i < 12; i++ {
		if err := l.Append(Entry{Store: "backup", Who: Who{Source: SourceHTTP, Route: fmt.Sprint(i)}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Append(Entry{Store: "other"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatalf("no rotation happened: %v", err)
	}
	if _, err := os.Stat(path + ".3"); err == nil {
		t.Error("kept more rotated files than asked")
	}
	got, err := l.Read("backup", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].Who.Route != "11" || got[1].Who.Route != "10" || got[2].Who.Route != "9" {
		t.Errorf("newest first: %+v", got)
	}
	all, _ := l.Read("", 0)
	if all[0].Store != "other" {
		t.Errorf("unfiltered read starts with %+v", all[0])
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}
}

func TestFromWithoutWho(t *testing.T) {
	if w := From(context.Background()); w.Source != SourceSystem {
		t.Errorf("From(bare) = %+v", w)
	}
	ctx := With(context.Background(), Who{Source: SourceAdmin})
	if From(ctx).Source != SourceAdmin {
		t.Error("With/From round trip")
	}
}
