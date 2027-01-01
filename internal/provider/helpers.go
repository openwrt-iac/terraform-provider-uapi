package provider

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/openwrt-iac/terraform-provider-uapi/internal/client"
)

func clientFromResourceConfigure(req resource.ConfigureRequest, resp *resource.ConfigureResponse) *client.Client {
	if req.ProviderData == nil {
		return nil
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected provider data",
			fmt.Sprintf("Expected *client.Client, got %T. This is a provider bug.", req.ProviderData),
		)
		return nil
	}
	return c
}

func clientFromDataSourceConfigure(req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) *client.Client {
	if req.ProviderData == nil {
		return nil
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError(
			"Unexpected provider data",
			fmt.Sprintf("Expected *client.Client, got %T. This is a provider bug.", req.ProviderData),
		)
		return nil
	}
	return c
}

func strVal(m map[string]any, key string) types.String {
	v, ok := m[key]
	if !ok || v == nil {
		return types.StringNull()
	}
	switch s := v.(type) {
	case string:
		return types.StringValue(s)
	default:
		return types.StringValue(fmt.Sprintf("%v", v))
	}
}

func boolVal(m map[string]any, key string) types.Bool {
	v, ok := m[key]
	if !ok || v == nil {
		return types.BoolNull()
	}
	if b, ok := v.(bool); ok {
		return types.BoolValue(b)
	}
	return types.BoolNull()
}

func int64Val(m map[string]any, key string) types.Int64 {
	v, ok := m[key]
	if !ok || v == nil {
		return types.Int64Null()
	}
	switch n := v.(type) {
	case float64:
		return types.Int64Value(int64(n))
	case int64:
		return types.Int64Value(n)
	case int:
		return types.Int64Value(int64(n))
	}
	return types.Int64Null()
}

// listVal converts a JSON string array into a types.List. uapi 3.0 answers null
// for an absent uci list rather than an empty array, and the distinction is the
// point: unset is not the same as set-to-empty. So absent or null becomes a null
// list, and only an actual array becomes a list, empty or otherwise.
func listVal(ctx context.Context, m map[string]any, key string) (types.List, diag.Diagnostics) {
	raw, ok := m[key]
	if !ok || raw == nil {
		return types.ListNull(types.StringType), nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return types.ListNull(types.StringType), nil
	}
	items := make([]string, 0, len(arr))
	for _, e := range arr {
		if s, ok := e.(string); ok {
			items = append(items, s)
		} else if e != nil {
			items = append(items, fmt.Sprintf("%v", e))
		}
	}
	return types.ListValueFrom(ctx, types.StringType, items)
}

// listValKeepEmpty is listVal for a read that has the planned or prior value at
// hand. uci cannot store an empty list, so uapi drops a `[]` on write and reads
// the absent option back as null. Terraform requires the applied value to equal
// a configured `[]`, so a known empty prior stays: both mean "no entries".
func listValKeepEmpty(ctx context.Context, m map[string]any, key string, prior types.List) (types.List, diag.Diagnostics) {
	v, d := listVal(ctx, m, key)
	if v.IsNull() && !prior.IsNull() && !prior.IsUnknown() && len(prior.Elements()) == 0 {
		return prior, d
	}
	return v, d
}

func putStr(m map[string]any, key string, v types.String) {
	if !v.IsNull() && !v.IsUnknown() {
		m[key] = v.ValueString()
	}
}

// putIntOrStr sends an integer-or-string union field: a value that parses as a
// whole number goes back as a number (uapi is type-strict), anything else as
// the string itself, such as `auto` on a wireless channel.
func putIntOrStr(m map[string]any, key string, v types.String) {
	if v.IsNull() || v.IsUnknown() {
		return
	}
	s := v.ValueString()
	if n, err := strconv.Atoi(s); err == nil {
		m[key] = n
		return
	}
	m[key] = s
}

func putBool(m map[string]any, key string, v types.Bool) {
	if !v.IsNull() && !v.IsUnknown() {
		m[key] = v.ValueBool()
	}
}

func putInt64(m map[string]any, key string, v types.Int64) {
	if !v.IsNull() && !v.IsUnknown() {
		m[key] = v.ValueInt64()
	}
}

// boolValDefault maps a read-only/computed boolean, defaulting to false when the
// API omits it (used for has_* companions of write-only fields).
func boolValDefault(m map[string]any, key string) types.Bool {
	v := boolVal(m, key)
	if v.IsNull() {
		return types.BoolValue(false)
	}
	return v
}

// mergeDelta is the RFC 7396 merge patch that turns the prior request body
// into the planned one: each key whose value changed, and null for each key
// that the planned body no longer has. body() leaves out null and unknown
// values alike, so a planned unknown would read as a removal. A PATCH is only
// sent when the discriminator is unchanged, and the plan modifiers then leave
// no sent attribute unknown.
func mergeDelta(planned, prior map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range planned {
		if !reflect.DeepEqual(v, prior[k]) {
			out[k] = v
		}
	}
	for k := range prior {
		if _, ok := planned[k]; !ok {
			out[k] = nil
		}
	}
	return out
}

// clearOmitted adds a null to a merge PATCH body for each clear-on-omit key that
// the body leaves out and that prior holds a value for, and gives these keys.
// prior is the current object of the router, or the request body of the prior
// state.
func clearOmitted(body, prior map[string]any, keys []string) []string {
	var cleared []string
	for _, k := range keys {
		if _, set := body[k]; set {
			continue
		}
		if v, ok := prior[k]; ok && v != nil {
			body[k] = nil
			cleared = append(cleared, k)
		}
	}
	return cleared
}

// warnClearedOnCreate names each value that the create of a singleton removed.
// The create plan does not show such a removal, for example of the
// ednspacket_max of a stock dnsmasq.
func warnClearedOnCreate(cleared []string, cur map[string]any, label string, diags *diag.Diagnostics) {
	if len(cleared) == 0 {
		return
	}
	held := make([]string, len(cleared))
	for i, k := range cleared {
		held[i] = k + " = " + uciText(cur[k])
	}
	diags.AddWarning("The apply removed options of the "+label,
		fmt.Sprintf("The router held %s. The configuration does not set these options, and uapi removes such an option when a write leaves it out. To keep one, set it in the configuration.", strings.Join(held, ", ")))
}

// uciText formats a JSON value as uci stores it. A JSON number decodes to a
// float64, which %v prints as 1e+06 from one million up.
func uciText(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

func putList(ctx context.Context, m map[string]any, key string, v types.List, diags *diag.Diagnostics) {
	if v.IsNull() || v.IsUnknown() {
		return
	}
	var items []string
	diags.Append(v.ElementsAs(ctx, &items, false)...)
	m[key] = items
}

// importByID resolves an imported id, adopting the section first when it is not
// yet uapi-managed, and writes the resulting id into state. Adoption mutates the
// router (it renames the underlying uci section), so it emits a warning that
// names the old and new ids.
func importByID(ctx context.Context, c *client.Client, collection, label string, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id, adopted, err := resolveImportID(ctx, c, collection, req.ID)
	if err != nil {
		resp.Diagnostics.AddError("Error importing "+label, err.Error())
		return
	}
	// Only an anonymous section (cfgXXXX) is renamed on adopt, which changes the
	// id and mutates the router; warn so the operator notices. A named section is
	// adopted in place (uapi >= 2.2.0): the id is unchanged and uci state is not
	// touched, so the import is non-mutating and needs no warning.
	if adopted && id != req.ID {
		resp.Diagnostics.AddWarning(
			"Adopted and renamed an anonymous section",
			fmt.Sprintf("%s %q was an unmanaged anonymous section, so it was adopted and renamed to %q. "+
				"This import mutated the router; the resource id is now %q.", label, req.ID, id, id),
		)
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

// resolveImportID looks up an imported id and, when the section is not yet
// uapi-managed, adopts it (renaming it to a stable ULID). adopted reports
// whether an adoption (a mutating rename) took place.
func resolveImportID(ctx context.Context, c *client.Client, collection, importedID string) (id string, adopted bool, err error) {
	obj, _, found, err := c.GetObject(ctx, fmt.Sprintf("/%s/%s", collection, importedID))
	if err != nil {
		return "", false, err
	}
	if !found {
		return "", false, fmt.Errorf("no resource found at /%s/%s", collection, importedID)
	}
	if managed, ok := obj["managed"].(bool); ok && !managed {
		adoptedObj, _, err := c.Post(ctx, fmt.Sprintf("/%s/%s/adopt", collection, importedID), nil, "")
		if err != nil {
			return "", false, fmt.Errorf("adopting unmanaged section: %w", err)
		}
		if newID, ok := adoptedObj["id"].(string); ok && newID != "" {
			return newID, true, nil
		}
		return "", false, fmt.Errorf("adopt response missing id")
	}
	if existingID, ok := obj["id"].(string); ok && existingID != "" {
		return existingID, false, nil
	}
	return importedID, false, nil
}

// writeErr standardizes diagnostics for write failures, giving the 412 stale
// If-Match case a clear, actionable message instead of a raw error envelope.
func writeErr(diags *diag.Diagnostics, action, label string, err error) {
	if client.IsPreconditionFailed(err) {
		diags.AddError(
			label+" changed outside Terraform",
			"The "+label+" was modified on the router since Terraform last read it (If-Match / ETag mismatch). "+
				"Run a refresh (or re-plan) to pick up the current state, then retry.\n\n"+err.Error(),
		)
		return
	}
	if client.IsFieldConflict(err) {
		diags.AddError(
			"Error "+action+" "+label,
			"A uci section with this id or name already exists on the router. To manage it, "+
				"`terraform import` it (an unmanaged named section is adopted in place, "+
				"keeping its name), or choose a different `id`.\n\n"+err.Error(),
		)
		return
	}
	diags.AddError("Error "+action+" "+label, err.Error())
}
