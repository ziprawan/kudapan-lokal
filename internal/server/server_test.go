package server

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	cases := []struct {
		in      string
		want    ID
		wantErr bool
	}{
		{"en", EN, false},
		{"EN", EN, false},
		{" global ", EN, false},
		{"jp", JP, false},
		{"JP", JP, false},
		{"Japan", JP, false},
		{"", "", true},
		{"kr", "", true},
		{"all", "", true},
	}
	for _, tc := range cases {
		got, err := Parse(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("Parse(%q) error = %v, wantErr %v", tc.in, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("Parse(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseFollowTargets(t *testing.T) {
	cases := []struct {
		in      string
		want    []ID
		wantErr bool
	}{
		{"en", []ID{EN}, false},
		{"global", []ID{EN}, false},
		{"jp", []ID{JP}, false},
		{"japan", []ID{JP}, false},
		{"all", []ID{EN, JP}, false},
		{"BOTH", []ID{EN, JP}, false},
		{"", nil, true},
		{"tw", nil, true},
	}
	for _, tc := range cases {
		got, err := ParseFollowTargets(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseFollowTargets(%q) error = %v, wantErr %v", tc.in, err, tc.wantErr)
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ParseFollowTargets(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestLabelsAndTags(t *testing.T) {
	if !EN.Valid() || !JP.Valid() || ID("kr").Valid() {
		t.Fatalf("unexpected Valid() results")
	}
	if EN.Label() != "Global (EN)" || EN.Tag() != "[EN]" || EN.String() != "en" {
		t.Errorf("unexpected EN metadata: label=%q tag=%q str=%q", EN.Label(), EN.Tag(), EN.String())
	}
	if JP.Label() != "Japan (JP)" || JP.Tag() != "[JP]" || JP.String() != "jp" {
		t.Errorf("unexpected JP metadata: label=%q tag=%q str=%q", JP.Label(), JP.Tag(), JP.String())
	}
}

func TestNewPaths(t *testing.T) {
	def := NewPaths("")
	if def.Root != DefaultDataPath {
		t.Fatalf("default root = %q, want %q", def.Root, DefaultDataPath)
	}
	if def.State != filepath.Join("data", "state.json") {
		t.Errorf("State = %q", def.State)
	}
	if def.AppDB != filepath.Join("data", "app.db") {
		t.Errorf("AppDB = %q", def.AppDB)
	}
	if def.LogFile != filepath.Join("data", "bot.log") {
		t.Errorf("LogFile = %q", def.LogFile)
	}
	if def.ManifestDB(EN) != filepath.Join("data", "en", "manifest.db") {
		t.Errorf("ManifestDB(EN) = %q", def.ManifestDB(EN))
	}
	if def.MasterDB(JP) != filepath.Join("data", "jp", "master.mdb") {
		t.Errorf("MasterDB(JP) = %q", def.MasterDB(JP))
	}
	if def.BundleDir(JP) != filepath.Join("data", "jp", "dat") {
		t.Errorf("BundleDir(JP) = %q", def.BundleDir(JP))
	}

	custom := NewPaths("  /srv/kudapan/  ")
	wantRoot := filepath.Clean("/srv/kudapan")
	if custom.Root != wantRoot {
		t.Errorf("custom root = %q, want %q", custom.Root, wantRoot)
	}
	if custom.MasterDB(EN) != filepath.Join(wantRoot, "en", "master.mdb") {
		t.Errorf("custom MasterDB(EN) = %q", custom.MasterDB(EN))
	}
}
