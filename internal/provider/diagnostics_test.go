package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/openwrt-iac/terraform-provider-uapi/internal/client"
)

// A server older than uapi 3.3.0 answers no state_dirs, and the read must
// answer a null map, not a provider panic: a zero types.Map carries a nil
// element type, and ToTerraformValue reads m.ElementType before its null
// branch, so an unassigned field kills the state encode. The literal in Read
// initializes it; this pins that. The fields of uapi 3.5.0 (limits,
// interrupted_writes) read null against an older server in the same way.
func TestDiagnosticsStateDirsMissingReadsNull(t *testing.T) {
	m := readDiagnostics(t, map[string]any{"version": "3.2.0"})
	if !m.StateDirs.IsNull() {
		t.Errorf("state_dirs = %v, want null", m.StateDirs)
	}
	if m.Limits != nil {
		t.Errorf("limits = %+v, want null", m.Limits)
	}
	if m.InterruptedWrites != nil {
		t.Errorf("interrupted_writes = %v, want null: an older server reported nothing, which is not an empty report", m.InterruptedWrites)
	}
}

// A router that has logged no error answers an empty ring, and a configuration
// takes length() of it, which fails on null.
func TestDiagnosticsEmptyRecentErrorsReadsEmptyList(t *testing.T) {
	m := readDiagnostics(t, map[string]any{"version": "4.1.0", "recent_errors": []any{}})
	if m.RecentErrors == nil || len(m.RecentErrors) != 0 {
		t.Errorf("recent_errors = %#v, want an empty list", m.RecentErrors)
	}
}

func readDiagnostics(t *testing.T, answer map[string]any) diagnosticsModel {
	t.Helper()
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, answer, "")
	}))
	defer srv.Close()

	d := &diagnosticsDataSource{client: client.New(srv.URL, "tok", false, "test")}
	schemaResp := &datasource.SchemaResponse{}
	d.Schema(ctx, datasource.SchemaRequest{}, schemaResp)

	typ := schemaResp.Schema.Type().TerraformType(ctx)
	attrTypes := typ.(tftypes.Object).AttributeTypes
	nullVals := map[string]tftypes.Value{}
	for name, at := range attrTypes {
		nullVals[name] = tftypes.NewValue(at, nil)
	}
	nullObj := tftypes.NewValue(typ, nullVals)
	req := datasource.ReadRequest{Config: tfsdk.Config{Raw: nullObj, Schema: schemaResp.Schema}}
	resp := &datasource.ReadResponse{
		State: tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(typ, nil)},
	}
	d.Read(ctx, req, resp)
	if resp.Diagnostics.HasError() {
		t.Fatalf("the read failed: %v", resp.Diagnostics.Errors())
	}
	var m diagnosticsModel
	resp.Diagnostics.Append(resp.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		t.Fatalf("decoding the read state: %v", resp.Diagnostics.Errors())
	}
	return m
}
