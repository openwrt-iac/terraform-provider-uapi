package main

import (
	"encoding/json"
	"flag"
	"go/format"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "update golden files in testdata/")

// fixtureProps exercises every field-classification branch the generator has:
// required string, optional+computed string/int/bool/list, write-only string/list,
// read-only bool/string, and create-only (also marked deprecated, to pin the
// DeprecationMessage path). buildResource sorts field names, so output is stable.
func fixtureProps() map[string]specProp {
	return map[string]specProp{
		"name":       {Type: "string"},
		"weight":     {Type: "integer"},
		"flag":       {Type: "boolean"},
		"tags":       {Type: "array"},
		"secret":     {Type: "string", WriteOnly: true},
		"secretlist": {Type: "array", WriteOnly: true},
		"has_secret": {Type: "boolean", ReadOnly: true},
		"note":       {Type: "string", ReadOnly: true},
		"wgname":     {Type: "string", Description: "Create-only kernel name.", Deprecated: true},
		"lockedname": {Type: "string", Description: "Strict create-only name."},
		"clearable":  {Type: "string", Description: "Clear-on-omit field.", XClearOnOmit: true},
		"clearlist":  {Type: []any{"array", "string", "null"}, Description: "Clear-on-omit list.", XClearOnOmit: true},
		"tuner":      {Type: []any{"integer", "string", "null"}, Description: "Number-or-keyword union."},
		// A non-discriminator field may publish its accepted write values as
		// numbers (uapi 3.3.0 network rules `tos`): the parse must tolerate
		// them, and the field loop reads the enum nowhere else.
		"level": {Type: "integer", Enum: []any{0, 4, 8}, Description: "Numeric-enum integer."},
	}
}

func fixtureNested() *nested {
	return &nested{Name: "match", GoType: "labThingMatch", Fields: []field{
		{Name: "k", GoName: "K", GoType: "types.String", Kind: "required", Desc: "k."},
		{Name: "vs", GoName: "Vs", GoType: "types.List", Kind: "optcomp", Desc: "vs.", WriteDesc: "Resource-only vs."},
	}}
}

func goldenCases() map[string]string {
	collection := descriptor{
		Type: "lab_thing", Schema: "LabThings", Collection: "lab/things",
		Kind: "collection", Label: "lab thing", GenDataSource: true, Nested: fixtureNested(),
		CreateOnly: []string{"wgname", "lockedname"}, IntStr: []string{"tuner"},
		// `tags` is also scoped, which pins the order: Descs, scope, WriteDescs.
		WriteDescs: map[string]string{"tags": "Resource-only tags.", "clearable": "Resource-only clearable."},
	}
	singleton := descriptor{
		Type: "lab_single", Schema: "LabSingle", Collection: "lab/single",
		Kind: "singleton", Label: "lab single", GenDataSource: true,
		CreateOnly: []string{"wgname", "lockedname"}, IntStr: []string{"tuner"},
	}
	// v3 splits request and response. The fixture uses the same property set for
	// both, so every field stays writable and the split is exercised without the
	// golden output changing shape.
	// checkNestedClear needs the fields of `match` inline in the spec.
	collProps := fixtureProps()
	collProps["match"] = specProp{Type: "object", Properties: map[string]specProp{"k": {Type: "string"}, "vs": {Type: "array"}}}
	cr := buildResource(collection, collProps, collProps, []string{"name"})
	// A scope table switching on `name`: `off` takes neither `flag` nor `tags`.
	// The entry that only requires a field is skipped, as uapi enforces it.
	scoped := fixtureProps()
	scoped["name"] = specProp{Type: "string", Enum: []any{"on", "off"}}
	var conds []specCond
	if err := json.Unmarshal([]byte(`[
		{"if": {"properties": {"name": {"const": "on"}}}, "then": {"required": ["weight"]}},
		{"if": {"properties": {"name": {"enum": ["off"]}}}, "then": {"properties": {"tags": {"type": "null"}, "flag": {"type": "null"}}}}
	]`), &conds); err != nil {
		panic(err)
	}
	applyScope(&cr, conds, scoped)
	// The clear-on-omit fields pin the create of a singleton: a read, a PATCH
	// with its ETag, and a warning after the PATCH.
	sr := buildResource(singleton, fixtureProps(), fixtureProps(), nil)
	// A runtime data source builds its model from a zero resource model, so it
	// takes its own branch for a write-only list.
	withRuntime := descriptor{
		Type: "lab_radio", Schema: "LabRadios", Collection: "lab/radios",
		Kind: "collection", Label: "lab radio", GenDataSource: true, Runtime: "wireless",
		CreateOnly: []string{"wgname", "lockedname"}, IntStr: []string{"tuner"},
		WriteDescs: map[string]string{"tags": "Resource-only tags."},
	}
	rr := buildResource(withRuntime, fixtureProps(), fixtureProps(), []string{"name"})
	// The wireguard runtime shape, for the peer data source.
	withWgRuntime := descriptor{
		Type: "lab_wg", Schema: "LabWgs", Collection: "lab/wgs",
		Kind: "collection", Label: "lab wg", GenDataSource: true, Runtime: "wireguard",
		CreateOnly: []string{"wgname", "lockedname"}, IntStr: []string{"tuner"},
		WriteDescs: map[string]string{"tags": "Resource-only tags."},
	}
	wr := buildResource(withWgRuntime, fixtureProps(), fixtureProps(), []string{"name"})
	// A PatchUpdates resource: the Update is an unconditional merge PATCH.
	withPatch := descriptor{
		Type: "lab_patch", Schema: "LabPatches", Collection: "lab/patches",
		Kind: "collection", Label: "lab patch", GenDataSource: true, PatchUpdates: true, PostReadWarn: "labWarn",
		CreateOnly: []string{"wgname", "lockedname"}, IntStr: []string{"tuner"},
	}
	pr := buildResource(withPatch, fixtureProps(), fixtureProps(), []string{"name"})
	return map[string]string{
		"lab_thing_resource.go.golden":    renderResource(cr),
		"lab_thing_data_source.go.golden": renderDataSource(cr),
		"lab_single_resource.go.golden":   renderResource(sr),
		"lab_radio_data_source.go.golden": renderDataSource(rr),
		"lab_wg_data_source.go.golden":    renderDataSource(wr),
		"lab_patch_resource.go.golden":    renderResource(pr),
	}
}

func TestGoldenRender(t *testing.T) {
	for name, got := range goldenCases() {
		// The emitted source must be valid, gofmt-stable Go; compare the formatted form.
		formatted, err := format.Source([]byte(got))
		if err != nil {
			t.Fatalf("%s: emitted invalid Go: %v", name, err)
		}
		path := filepath.Join("testdata", name)
		if *update {
			if err := os.WriteFile(path, formatted, 0o644); err != nil {
				t.Fatalf("write golden %s: %v", name, err)
			}
			continue
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read golden %s (run `go test ./internal/gen -update`): %v", name, err)
		}
		if string(formatted) != string(want) {
			t.Errorf("%s drifted from golden; run `go test ./internal/gen -update` and review the diff", name)
		}
	}
}

func TestWriteDescsProblem(t *testing.T) {
	model := func() resModel {
		return resModel{
			Fields: []field{
				{Name: "name", Kind: "optcomp", Desc: "Name."},
				{Name: "key", Kind: "writeonly", Desc: "Removing it from the configuration keeps it."},
				{Name: "wgname", Kind: "createonly", Desc: "Spec text: ignored after the apply that created it."},
			},
			Nested: &nested{Name: "match", Fields: []field{{Name: "k", Kind: "required", Desc: "k."}}},
		}
	}
	cases := []struct {
		name   string
		change func(*resModel, *descriptor)
		want   string
	}{
		{"clean", func(*resModel, *descriptor) {}, ""},
		{"field", func(r *resModel, _ *descriptor) { r.Fields[0].Desc = "Name. Unset, the configuration keeps it." }, "description of name"},
		{"capital", func(r *resModel, _ *descriptor) { r.Fields[0].Desc = "Name. The apply still succeeds." }, "description of name"},
		{"nested", func(r *resModel, _ *descriptor) { r.Nested.Fields[0].Desc = "k. When it changes, the plan sets it." }, "description of match.k"},
		{"no data source", func(r *resModel, d *descriptor) {
			r.Fields[0].Desc = "Name. The apply still succeeds."
			d.GenDataSource = false
		}, ""},
		{"unknown key", func(_ *resModel, d *descriptor) { d.WriteDescs["nope"] = "x." }, "WriteDescs names nope"},
		{"nested key", func(_ *resModel, d *descriptor) { d.WriteDescs["k"] = "x." }, "WriteDescs names k"},
	}
	for _, c := range cases {
		r := model()
		d := descriptor{GenDataSource: true, WriteDescs: map[string]string{"name": "Removing it from the configuration removes it."}}
		c.change(&r, &d)
		got := writeDescsProblem(r, d)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestResourceDescTrimsWriteDesc(t *testing.T) {
	f := field{Desc: "Read.", WriteDesc: " Write. "}
	if got := f.resourceDesc(); got != "Read. Write." {
		t.Errorf("resourceDesc = %q", got)
	}
}
