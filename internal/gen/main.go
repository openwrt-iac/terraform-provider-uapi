// Command gen reads the vendored uapi OpenAPI spec (openapi.json) plus a
// hand-maintained descriptor overlay (descriptors.go) and emits the uniform
// CRUD/singleton resource and data-source files for the provider, along with a
// registration file. Field names and types (string/int64/bool/list), plus the
// writeOnly/readOnly flags, come straight from the spec, as does the table of
// fields that a proto does not take (scope.go); required-ness, nested
// structure (match), kind, and labels come from the overlay. Run via
// `go generate ./...`.
//
// Specials (packages, password, authorized_keys, cron_jobs, leases, leases6,
// token, whoami, healthz, diagnostics) and the runtime-bearing interface/wireless
// data sources are hand-written and NOT generated.
package main

import (
	"encoding/json"
	"fmt"
	"go/format"
	"os"
	"regexp"
	"sort"
	"strings"
)

type specProp struct {
	Type         any    `json:"type"` // "string" | ["string","null"] | "integer" | "boolean" | "array" | "object"
	WriteOnly    bool   `json:"writeOnly"`
	ReadOnly     bool   `json:"readOnly"`
	Description  string `json:"description"`
	Deprecated   bool   `json:"deprecated"`
	XClearOnOmit bool   `json:"x-uapi-clear-on-omit"`
	Enum         []any  `json:"enum"`
	Default      any    `json:"default"`
	// Properties is read only for the nested match block, whose fields come
	// from the descriptor; checkNestedClear compares their kinds to the flags.
	Properties map[string]specProp `json:"properties"`
}

// specCond is one `allOf` entry of a request schema: `if` names a discriminator
// field and the values it matches, `then` constrains other fields.
type specCond struct {
	If struct {
		Properties map[string]struct {
			Const any      `json:"const"`
			Enum  []string `json:"enum"`
		} `json:"properties"`
	} `json:"if"`
	Then struct {
		Properties map[string]specProp `json:"properties"`
	} `json:"then"`
}

func main() {
	raw, err := os.ReadFile("internal/gen/openapi.json")
	must(err)
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]specProp `json:"properties"`
				Required   []string            `json:"required"`
				AllOf      []specCond          `json:"allOf"`
			} `json:"schemas"`
		} `json:"components"`
	}
	must(json.Unmarshal(raw, &doc))

	var resCtors, dsCtors []string
	for _, d := range descriptors {
		// uapi 3.0 splits every resource in two. The response carries every field
		// (it is a strict superset of the request), so it supplies the attribute
		// set; the request supplies required-ness and, by what it omits, which
		// fields the caller may write at all.
		res, ok := doc.Components.Schemas[d.Schema+"Response"]
		if !ok {
			fail("schema %qResponse not in spec", d.Schema)
		}
		req, ok := doc.Components.Schemas[d.Schema+"Request"]
		if !ok {
			fail("schema %qRequest not in spec: a resource with no request schema is read-only or removed, and needs no descriptor", d.Schema)
		}
		r := buildResource(d, res.Properties, req.Properties, req.Required)
		applyScope(&r, req.AllOf, req.Properties)
		if _, ok := examples[d.Type]; !ok && (r.Nested != nil || r.hasRequired()) {
			fail("descriptor %s: add its resource.tf body to examples in examples.go", d.Type)
		}
		if msg := writeDescsProblem(r, d); msg != "" {
			fail("descriptor %s: %s", d.Type, msg)
		}
		writeGo(fmt.Sprintf("internal/provider/%s_resource.go", d.Type), renderResource(r))
		resCtors = append(resCtors, "New"+r.Pascal+"Resource")
		writeExample("resources/uapi_"+d.Type, r)
		if d.GenDataSource {
			writeGo(fmt.Sprintf("internal/provider/%s_data_source.go", d.Type), renderDataSource(r))
			dsCtors = append(dsCtors, "New"+r.Pascal+"DataSource")
			writeExample("data-sources/uapi_"+d.Type, r)
		}
	}
	writeGo("internal/provider/zz_generated_registration.go", renderRegistration(resCtors, dsCtors))
	fmt.Printf("generated %d resources, %d data sources\n", len(resCtors), len(dsCtors))
}

// field is a fully-resolved attribute ready to template.
type field struct {
	Name       string // tfsdk + wire name
	GoName     string
	GoType     string // "types.String" | "types.Int64" | "types.Bool" | "types.List"
	Kind       string // "required" | "optcomp" | "optclear" | "writeonly" | "createonly" | "computedbool" | "computedstring" | "intstr"
	Desc       string
	WriteDesc  string // the sentences of descriptor.WriteDescs, which only the resource gives
	Deprecated bool   // spec `deprecated: true`: emit a DeprecationMessage
	// NullRefused marks an optcomp field whose null read is a stored value that
	// the daemon refuses or that uapi cannot read, while an absent one reads the
	// spec default. Its plan
	// must not copy a null prior: the PUT leaves the field out, which removes the
	// refused value, and the read then gives the default.
	NullRefused bool
}

type nested struct {
	Name   string
	GoType string
	Fields []field
}

type resModel struct {
	Type       string
	Pascal     string
	Camel      string
	Collection string
	Kind       string // "collection" | "singleton"
	Label      string
	Fields     []field
	Nested     *nested
	Scope      *scope
	GenDS      bool
	Runtime    string
	// PatchUpdates makes the generated Update a merge PATCH (RFC 7396 through
	// mergeDelta) instead of a PUT.
	PatchUpdates bool
	// PostReadWarn names a hand-written func(obj map[string]any, diags
	// *diag.Diagnostics) that the generated resource Read calls after the
	// model fill, for a refresh-time warning. The function decides silence for
	// itself.
	PostReadWarn string
	// SchemaVersion mirrors the descriptor's; > 0 emits a schema Version and
	// requires a matching StateUpgrader (see state_upgrades.go).
	SchemaVersion int
}

// resourceOnlyText finds the plain cases of a sentence that belongs in
// WriteDescs. Advice such as "set it to false" passes it.
var resourceOnlyText = regexp.MustCompile(`(?i)\b(the|a|an|next|each|every) (configuration|plan|apply)\b`)

func writeDescsProblem(r resModel, d descriptor) string {
	// A createonly field takes its text from the spec, which the overlay cannot move.
	check := func(f field) bool {
		return d.GenDataSource && f.Kind != "writeonly" && f.Kind != "createonly" && resourceOnlyText.MatchString(f.Desc)
	}
	names := map[string]bool{}
	for _, f := range r.Fields {
		names[f.Name] = true
		if check(f) {
			return fmt.Sprintf("the description of %s speaks of the configuration, a plan or an apply, which a data source has none of: move that sentence to WriteDescs", f.Name)
		}
	}
	if r.Nested != nil {
		for _, f := range r.Nested.Fields {
			if check(f) {
				return fmt.Sprintf("the description of %s.%s speaks of the configuration, a plan or an apply, which a data source has none of: move that sentence to the WriteDesc of the field in its nested block", r.Nested.Name, f.Name)
			}
		}
	}
	keys := make([]string, 0, len(d.WriteDescs))
	for k := range d.WriteDescs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !names[k] {
			return fmt.Sprintf("WriteDescs names %s, which is not a field: a field of a nested block takes its own WriteDesc", k)
		}
	}
	return ""
}

func (f field) resourceDesc() string {
	if w := strings.TrimSpace(f.WriteDesc); w != "" {
		return f.Desc + " " + w
	}
	return f.Desc
}

func (r resModel) hasRequired() bool {
	for _, f := range r.Fields {
		if f.Kind == "required" {
			return true
		}
	}
	return false
}

func (r resModel) hasCreateOnly() bool {
	for _, f := range r.Fields {
		if f.Kind == "createonly" {
			return true
		}
	}
	return false
}

// needsCreateFlag reports whether body() takes a `create bool` parameter: true
// when the resource has a create-only input to gate. Every collection has one
// now (the settable id, uapi >= 2.2.0); singletons only if they carry a
// create-only field (none do today).
func (r resModel) needsCreateFlag() bool {
	return r.Kind == "collection" || r.hasCreateOnly()
}

// dsFields drops create-only fields: they are caller-supplied write inputs the
// API never returns, so they would only ever be null on a (read-only) data
// source. Used by the runtime data source, which has a dedicated DS model.
func (r resModel) dsFields() []field {
	out := make([]field, 0, len(r.Fields))
	for _, f := range r.Fields {
		if f.Kind != "createonly" {
			out = append(out, f)
		}
	}
	return out
}

// buildResource takes the response properties as the attribute set, plus the
// request properties and its required array. A response field absent from the
// request is not writable, whatever its flags say, so it is emitted computed.
func buildResource(d descriptor, props, writable map[string]specProp, required []string) resModel {
	r := resModel{
		Type: d.Type, Pascal: pascal(d.Type), Camel: camel(d.Type),
		Collection: d.Collection, Kind: d.Kind, Label: d.Label,
		GenDS: d.GenDataSource, Runtime: d.Runtime, PatchUpdates: d.PatchUpdates, PostReadWarn: d.PostReadWarn,
		SchemaVersion: d.SchemaVersion,
	}
	// required-ness comes from the spec's top-level `required` array (the
	// unconditional set). `match` is the nested block, handled via d.Nested.
	req := map[string]bool{}
	for _, x := range required {
		if x != "match" {
			req[x] = true
		}
	}
	createOnly := map[string]bool{}
	for _, x := range d.CreateOnly {
		createOnly[x] = true
	}
	intStr := map[string]bool{}
	for _, x := range d.IntStr {
		intStr[x] = true
	}
	names := make([]string, 0, len(props))
	for n := range props {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if n == "id" || n == "managed" || n == "runtime" {
			continue
		}
		p := props[n]
		if typeOf(p) == "object" {
			continue // nested (match) comes from the descriptor, not the spec
		}
		// Not in the request schema: the caller cannot set it, so it is computed
		// regardless of whether the response bothered to flag it readOnly.
		if _, ok := writable[n]; !ok {
			p.ReadOnly = true
		}
		f := field{Name: n, GoName: pascal(n), Desc: d.Desc(n), WriteDesc: d.WriteDescs[n], Deprecated: p.Deprecated}
		// createonly fields (e.g. an interface `name`): caller-supplied at create,
		// immutable, never returned, rejected on PUT/PATCH. Use the spec's own
		// description since these are too special for the commonDesc table.
		if createOnly[n] {
			f.GoType, f.Kind = "types.String", "createonly"
			if p.Description != "" {
				f.Desc = p.Description
			}
			r.Fields = append(r.Fields, f)
			continue
		}
		// An integer-or-string union carries a number or a keyword on the wire
		// (today only wireless channel: 0-233 or "auto"). Int64 silently drops
		// the keyword, so the state goes null where the router stores text, a
		// PUT then omits the key, and uapi's diff_apply removes the option.
		// Such a union must be declared intstr in the descriptor; fail rather
		// than guess.
		if intStrUnion(p) {
			if !intStr[n] {
				fail("field %q on %s is an integer-or-string union, which has no default emission; declare it in the descriptor's IntStr", n, d.Type)
			}
			if createOnly[n] {
				fail("field %q on %s is declared both create-only and intstr; pick one", n, d.Type)
			}
			if p.ReadOnly || p.WriteOnly {
				fail("intstr field %q on %s is read-only or write-only, which the kind does not emit", n, d.Type)
			}
			if req[n] {
				fail("intstr field %q on %s is required, which the kind does not emit", n, d.Type)
			}
			if f.Deprecated {
				fail("intstr field %q on %s is deprecated, but the DeprecationMessage emission was removed in 3.0.0", n, d.Type)
			}
			f.GoType, f.Kind = "types.String", "intstr"
			r.Fields = append(r.Fields, f)
			continue
		}
		switch {
		case p.ReadOnly:
			// Only bool and string have a computed emission. A read-only list or
			// integer would silently become a computed string, so refuse instead:
			// today's read-only set is has_* booleans plus network_interface.ipaddr.
			switch typeOf(p) {
			case "boolean":
				f.GoType, f.Kind = "types.Bool", "computedbool"
			case "string":
				f.GoType, f.Kind = "types.String", "computedstring"
			default:
				fail("read-only field %q on %s has type %q, which has no computed emission; add one in resAttr", n, d.Type, typeOf(p))
			}
		case p.WriteOnly:
			f.GoType, f.Kind = goType(p), "writeonly"
		default:
			f.GoType = goType(p)
			if req[n] {
				f.Kind = "required"
			} else if p.XClearOnOmit {
				// uapi marks a caller-owned field whose fromUci reads back null when
				// absent: model it plain Optional (not Optional+Computed) so omitting
				// it from config clears it instead of being sticky. The spec lint
				// guarantees the safe `section.X ?? null` shape and a nullable type.
				f.Kind = "optclear"
			} else {
				f.Kind = "optcomp"
				// A merge PATCH leaves an omitted field alone, so only a PUT update
				// removes the refused value and reads the default back.
				f.NullRefused = nullableWithDefault(p) && d.Kind == "collection" && !d.PatchUpdates
			}
		}
		// createonly carries its own message (it reuses the description, which is
		// written as a notice); every other kind resolves one here. Kinds beyond
		// these two paths would drop the flag silently, so fail loudly instead.
		// uapi 3.0 removed every field it had deprecated, so no emission path is
		// carried for one. Restoring it means re-adding the deprecatedOptionalComputed*
		// helpers and the resAttr branch that calls them (both removed in provider
		// 3.0.0, see git history for the shape). Fail rather than drop the flag.
		if f.Deprecated {
			fail("field %q on %s is deprecated, but the DeprecationMessage emission was removed in 3.0.0; restore the deprecatedOptionalComputed* helpers and the resAttr branch", n, d.Type)
		}
		r.Fields = append(r.Fields, f)
	}
	r.Nested = d.Nested
	if r.Nested != nil {
		checkNestedClear(d.Type, r.Nested, writable[r.Nested.Name].Properties)
	}
	return r
}

// checkNestedClear fails when a field of the nested block and the spec disagree
// on clear-on-omit. The descriptor sets those kinds by hand, so a flag that uapi
// adds or removes would otherwise leave a sticky field, or one that plans null.
func checkNestedClear(typ string, n *nested, props map[string]specProp) {
	for _, f := range n.Fields {
		p, ok := props[f.Name]
		if !ok {
			fail("field %s.%s on %s: the request schema of the spec does not list it inline, so its x-uapi-clear-on-omit flag cannot be checked", n.Name, f.Name, typ)
		}
		if p.XClearOnOmit != (f.Kind == "optclear") {
			fail("field %s.%s on %s: the spec sets x-uapi-clear-on-omit to %v, and the descriptor kind is %q; make them agree", n.Name, f.Name, typ, p.XClearOnOmit, f.Kind)
		}
	}
}

func typeOf(p specProp) string {
	switch t := p.Type.(type) {
	case string:
		return t
	case []any:
		// A union that admits an array is modelled as the array. uapi keeps `string`
		// in dhcp/hosts.tag so a writer may still send a scalar, but a response is
		// always an array, and the model has to match what comes back.
		for _, e := range t {
			if s, _ := e.(string); s == "array" {
				return "array"
			}
		}
		for _, e := range t {
			if s, _ := e.(string); s != "null" {
				return s
			}
		}
	}
	return "string"
}

// nullableWithDefault reports whether p admits null and declares a non-null
// default: the read gives the default for an absent value and null for one
// that the daemon refuses.
func nullableWithDefault(p specProp) bool {
	t, ok := p.Type.([]any)
	if !ok || p.Default == nil {
		return false
	}
	for _, e := range t {
		if s, _ := e.(string); s == "null" {
			return true
		}
	}
	return false
}

// intStrUnion reports whether p is a type union admitting both an integer and
// a string (null allowed): the wire value is a number or a keyword.
func intStrUnion(p specProp) bool {
	t, ok := p.Type.([]any)
	if !ok {
		return false
	}
	var hasInt, hasStr bool
	for _, e := range t {
		switch s, _ := e.(string); s {
		case "integer":
			hasInt = true
		case "string":
			hasStr = true
		}
	}
	return hasInt && hasStr
}

func goType(p specProp) string {
	switch typeOf(p) {
	case "integer":
		return "types.Int64"
	case "boolean":
		return "types.Bool"
	case "array":
		return "types.List"
	default:
		return "types.String"
	}
}

func pascal(snake string) string {
	parts := strings.Split(snake, "_")
	for i, p := range parts {
		if p == "" {
			continue
		}
		parts[i] = strings.ToUpper(p[:1]) + p[1:]
	}
	return strings.Join(parts, "")
}

func camel(snake string) string {
	p := pascal(snake)
	return strings.ToLower(p[:1]) + p[1:]
}

// titleFirst upper-cases only the first letter, leaving the rest of a
// multi-word label untouched (e.g. "unbound srv options" -> "Unbound srv
// options"). Used for the schema description; an article like "A" would read
// wrong against the plural/uncountable singleton labels.
func titleFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func writeGo(path, body string) {
	src, err := format.Source([]byte(body))
	if err != nil {
		// Write unformatted for debugging, then fail loudly.
		_ = os.WriteFile(path+".broken", []byte(body), 0o644)
		fail("gofmt %s: %v", path, err)
	}
	must(os.WriteFile(path, src, 0o644))
}

func writeExample(dir string, r resModel) {
	base := "examples/" + dir
	must(os.MkdirAll(base, 0o755))
	if strings.HasPrefix(dir, "resources/") {
		must(os.WriteFile(base+"/resource.tf", []byte(exampleResource(r)), 0o644))
		if r.Kind == "collection" {
			must(os.WriteFile(base+"/import.sh", []byte(exampleImport(r)), 0o644))
		}
	} else {
		must(os.WriteFile(base+"/data-source.tf", []byte(exampleDataSource(r)), 0o644))
	}
}

func must(err error) {
	if err != nil {
		fail("%v", err)
	}
}

func fail(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "gen: "+f+"\n", a...)
	os.Exit(1)
}
