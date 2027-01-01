package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/openwrt-iac/terraform-provider-uapi/internal/client"
)

func computedIDAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		Computed:      true,
		Description:   "Stable resource id assigned by uapi (a prefixed ULID).",
		PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

func computedNameIDAttribute(what string) schema.StringAttribute {
	a := computedIDAttribute()
	a.Description = "Resource id: uapi uses the " + what + " name as the id."
	return a
}

// optionalComputedIDAttribute is the id of a collection resource: settable at
// create to pick the uci section name (uapi >= 2.2.0), otherwise server-assigned.
// RequiresReplace because the section name is create-only (a rename is a new
// section); UseStateForUnknown keeps a server-assigned id stable so an unset id
// never shows a perpetual diff. Setting id to an existing section's name lets
// `terraform import` then plan reconcile with no replace.
func optionalComputedIDAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		Optional:    true,
		Computed:    true,
		Description: "Resource id. Set it at create to choose the uci section name (e.g. `lan`); omit it to let uapi assign a prefixed ULID. Create-only: changing it forces replacement.",
		PlanModifiers: []planmodifier.String{
			stringplanmodifier.RequiresReplace(),
			stringplanmodifier.UseStateForUnknown(),
		},
	}
}

func managedAttribute() schema.BoolAttribute {
	return schema.BoolAttribute{
		Computed:      true,
		Description:   "Whether the underlying uci section is uapi-managed.",
		PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
	}
}

// etagAttribute carries the uapi ETag of the last read/write so Update and
// Delete can send If-Match for optimistic concurrency. Plain Computed (no
// UseStateForUnknown): the value genuinely changes on every write.
func etagAttribute() schema.StringAttribute {
	return schema.StringAttribute{
		Computed:    true,
		Description: "Opaque ETag of the resource's current state, used for If-Match optimistic concurrency.",
	}
}

// The optionalComputed* helpers cover fields uapi normalizes or defaults
// server-side. Optional+Computed plus UseStateForUnknown stops omitted fields
// from showing a perpetual diff against the value the server fills in.
func optionalComputedStringList(desc string) schema.ListAttribute {
	return schema.ListAttribute{
		ElementType:   types.StringType,
		Optional:      true,
		Computed:      true,
		Description:   desc,
		PlanModifiers: []planmodifier.List{listplanmodifier.UseStateForUnknown()},
	}
}

func optionalComputedString(desc string) schema.StringAttribute {
	return schema.StringAttribute{
		Optional:      true,
		Computed:      true,
		Description:   desc,
		PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

// optionalString is a plain Optional string (no Computed, no UseStateForUnknown):
// clear-on-omit. Removing it from config plans the value to null, which clears the
// uci option on the collection PUT (full replace drops the omitted field; the
// generator forbids this kind on singletons, whose PATCH merge would not clear).
// Used for fields uapi marks
// `x-uapi-clear-on-omit` (caller-owned, reads back null when absent), so omission
// does not stay sticky. Not for server-defaulted fields, which keep
// optionalComputed* to avoid perpetual diffs.
func optionalString(desc string) schema.StringAttribute {
	return schema.StringAttribute{
		Optional:    true,
		Description: desc,
	}
}

// optionalStringList is the list form of optionalString: clear-on-omit, so
// removing it from config plans null and the collection PUT drops it.
func optionalStringList(desc string) schema.ListAttribute {
	return schema.ListAttribute{
		ElementType: types.StringType,
		Optional:    true,
		Description: desc,
	}
}

// optionalInt64 is the integer form of optionalString: clear-on-omit.
func optionalInt64(desc string) schema.Int64Attribute {
	return schema.Int64Attribute{
		Optional:    true,
		Description: desc,
	}
}

// optionalBool is the boolean form of optionalString: clear-on-omit.
func optionalBool(desc string) schema.BoolAttribute {
	return schema.BoolAttribute{
		Optional:    true,
		Description: desc,
	}
}

func optionalComputedBool(desc string) schema.BoolAttribute {
	return schema.BoolAttribute{
		Optional:      true,
		Computed:      true,
		Description:   desc,
		PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
	}
}

// optionalComputedBoolNonNullState is optionalComputedBool for a field whose
// null read is a stored value that the daemon refuses, while an absent value
// reads a default (a firewall `enabled` or `masq` that fw4 cannot parse, an sqm
// `download` that is no integer). UseStateForUnknown would plan that null, but
// the PUT leaves the field out, which removes the refused value, and the read
// then gives the default: Terraform would report an inconsistent result. So a
// null prior stays unknown.
func optionalComputedBoolNonNullState(desc string) schema.BoolAttribute {
	return schema.BoolAttribute{
		Optional:      true,
		Computed:      true,
		Description:   desc,
		PlanModifiers: []planmodifier.Bool{useNonNullStateForUnknown{}},
	}
}

// optionalComputedInt64NonNullState is the integer form of optionalComputedBoolNonNullState.
func optionalComputedInt64NonNullState(desc string) schema.Int64Attribute {
	return schema.Int64Attribute{
		Optional:      true,
		Computed:      true,
		Description:   desc,
		PlanModifiers: []planmodifier.Int64{useNonNullStateForUnknown{}},
	}
}

// optionalComputedStringNonNullState is the string form of optionalComputedBoolNonNullState.
func optionalComputedStringNonNullState(desc string) schema.StringAttribute {
	return schema.StringAttribute{
		Optional:      true,
		Computed:      true,
		Description:   desc,
		PlanModifiers: []planmodifier.String{useNonNullStateForUnknown{}},
	}
}

type useNonNullStateForUnknown struct{}

func (useNonNullStateForUnknown) Description(context.Context) string {
	return "Copies a non-null prior state value into an unknown planned value."
}

func (m useNonNullStateForUnknown) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (useNonNullStateForUnknown) PlanModifyBool(_ context.Context, req planmodifier.BoolRequest, resp *planmodifier.BoolResponse) {
	if req.StateValue.IsNull() || !req.PlanValue.IsUnknown() || req.ConfigValue.IsUnknown() {
		return
	}
	resp.PlanValue = req.StateValue
}

func (useNonNullStateForUnknown) PlanModifyInt64(_ context.Context, req planmodifier.Int64Request, resp *planmodifier.Int64Response) {
	if req.StateValue.IsNull() || !req.PlanValue.IsUnknown() || req.ConfigValue.IsUnknown() {
		return
	}
	resp.PlanValue = req.StateValue
}

func (useNonNullStateForUnknown) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.StateValue.IsNull() || !req.PlanValue.IsUnknown() || req.ConfigValue.IsUnknown() {
		return
	}
	resp.PlanValue = req.StateValue
}

func optionalComputedInt64(desc string) schema.Int64Attribute {
	return schema.Int64Attribute{
		Optional:      true,
		Computed:      true,
		Description:   desc,
		PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
	}
}

// diagsink lets resource code convert lists inline without threading diag slices through every call.
type diagsink struct {
	d *diag.Diagnostics
}

func newDiagsink(d *diag.Diagnostics) *diagsink {
	return &diagsink{d: d}
}

var _ client.Warner = (*diagsink)(nil)

// APIWarning makes diagsink a client.Warner, so an advisory response header
// becomes a Terraform warning instead of a debug log line nobody reads.
func (s *diagsink) APIWarning(summary, detail string) {
	s.d.AddWarning(summary, detail)
}

func (s *diagsink) list(v types.List, dd diag.Diagnostics) types.List {
	s.d.Append(dd...)
	return v
}
