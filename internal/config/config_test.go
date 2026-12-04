package config

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/viktorxia/immkv"
)

// TestParseStrictJSON 检查重复名字、拼错大小写、null 等错误写法都会被拒绝。
func TestParseStrictJSON(t *testing.T) {
	for _, input := range []string{
		`null`, `[]`, `{}`, `{"databases":[]}`, `{"databases":null}`, `{"databases":[null]}`,
		`{"Databases":[{"path":"a"}]}`, `{"databases":[{"Path":"a"}]}`,
		`{"databases":[{"path":"a"}],"databases":[{"path":"b"}]}`,
		`{"databases":[{"path":"a","p\u0061th":"b"}]}`,
		`{"databases":[{"path":"a","other":false}]}`, `{"databases":[{"path":"a"}],"other":1}`,
		`{"databases":[{"path":null}]}`, `{"databases":[{"path":""}]}`,
		`{"databases":[{"path":"a","prefix":null}]}`, `{"databases":[{"path":"a","prefix":"x_"}]}`,
		`{"databases":[{"path":"a","prefix":"_x"}]}`, `{"databases":[{"path":"a","prefix":"a-b"}]}`,
		`{"databases":[{"path":"a","fields":null}]}`, `{"databases":[{"path":"a","fields":[null]}]}`,
		`{"databases":[{"path":"a","fields":[""]}]}`, `{"databases":[{"path":"a","fields":["AF","AF"]}]}`,
		`{"databases":[{"path":"a","fields":[1]}]}`, `{"databases":[{"path":"a","aliases":null}]}`,
		`{"databases":[{"path":"a","aliases":{"AF":null}}]}`,
		`{"databases":[{"path":"a","aliases":{"AF":"X","AF":"Y"}}]}`,
		`{"databases":[{"path":"a","aliases":{"AF":"bad-name"}}]}`,
		`{"databases":[{"path":"a"}]} []`, `{"databases":[{"path":"a"}]} garbage`,
		"{\"databases\":[{\"path\":\"\xff\"}]}",
	} {
		// 每种错误写法单独检查，失败时可以直接看到是哪一段配置。
		t.Run(input, func(t *testing.T) {
			if _, err := Parse([]byte(input)); err == nil {
				t.Fatal("invalid config was accepted")
			}
		})
	}
}

// TestResolveOrderingAndNames 检查字段顺序，以及前缀和别名怎样决定输出名。
func TestResolveOrderingAndNames(t *testing.T) {
	cfg, err := Parse([]byte(`{"databases":[
		{"path":"relative/a","prefix":"lib.v1","fields":["AC","AF"],"aliases":{"AF":"af"}},
		{"path":"b","prefix":"","fields":[]}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Databases[0].Path != "relative/a" {
		t.Fatalf("changed relative path: %q", cfg.Databases[0].Path)
	}
	got, err := cfg.Resolve([]immkv.Schema{
		{{Name: "AF"}, {Name: "AC"}},
		{{Name: "1000G"}, {Name: "_X"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]SelectedField{{{1, "lib.v1_AC"}, {0, "af"}}, {{0, "1000G"}, {1, "_X"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// TestResolveInvalidSelection 检查字段不存在、别名指错字段或输出名不合法时会报错。
func TestResolveInvalidSelection(t *testing.T) {
	for _, tc := range []struct{ entry, want string }{
		{`"fields":["missing"]`, "missing"},
		{`"fields":["A"],"aliases":{"B":"other"}`, `"B"`},
		{`"prefix":"123"`, `"123_A"`},
		{`"fields":["bad-id"]`, `"bad-id"`},
	} {
		cfg, err := Parse([]byte(`{"databases":[{"path":"a",` + tc.entry + `}]}`))
		if err != nil {
			t.Fatal(err)
		}
		_, err = cfg.Resolve([]immkv.Schema{{{Name: "A"}, {Name: "B"}, {Name: "bad-id"}}})
		if err == nil || errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: got %v, want invalid config mentioning %s", tc.entry, err, tc.want)
		}
	}
}

// TestResolveReportsAllConflicts 检查同库和跨库的撞名会一起报出，并注明各字段来自哪里。
func TestResolveReportsAllConflicts(t *testing.T) {
	cfg, err := Parse([]byte(`{"databases":[
		{"path":"first","prefix":"p","aliases":{"B":"p_A"}},
		{"path":"second","aliases":{"C":"p_C","D":"p_A"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	_, err = cfg.Resolve([]immkv.Schema{
		{{Name: "A"}, {Name: "B"}, {Name: "C"}},
		{{Name: "C"}, {Name: "D"}},
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("got %v, want ErrConflict", err)
	}
	for _, want := range []string{`"p_A"`, `"p_C"`, `("first") field "A"`, `("first") field "B"`, `("first") field "C"`, `("second") field "C"`, `("second") field "D"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %s in %v", want, err)
		}
	}
}
