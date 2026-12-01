package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	fwresource "github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"

	"github.com/openwrt-iac/terraform-provider-uapi/internal/client"
)

func TestPackageFeedReadKeepsUpdateStatus(t *testing.T) {
	cases := []struct {
		name  string
		obj   map[string]any
		prior types.String
		want  types.String
	}{
		{"create", map[string]any{"update_status": "ok"}, types.StringUnknown(), types.StringValue("ok")},
		{"create without status", map[string]any{}, types.StringUnknown(), types.StringNull()},
		{"refresh", map[string]any{}, types.StringValue("apk update failed (exit 1)"), types.StringValue("apk update failed (exit 1)")},
		{"import", map[string]any{}, types.StringNull(), types.StringNull()},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := packageFeedModel{UpdateStatus: c.prior}
			(&packageFeedResource{}).read(context.Background(), c.obj, &m)
			if !m.UpdateStatus.Equal(c.want) {
				t.Errorf("update_status = %v, want %v", m.UpdateStatus, c.want)
			}
		})
	}
}

func TestFeedUpdateWarning(t *testing.T) {
	cases := []struct {
		status types.String
		warns  int
	}{
		{types.StringValue("ok"), 0},
		{types.StringNull(), 0},
		{types.StringValue("apk update failed (exit 1)"), 1},
		{types.StringValue("apk update did not finish within 30 s and was killed"), 1},
	}
	for _, c := range cases {
		var d diag.Diagnostics
		feedUpdateWarning(c.status, &d)
		if d.HasError() || d.WarningsCount() != c.warns {
			t.Errorf("status %v: %d warnings and errors %v, want %d warnings", c.status, d.WarningsCount(), d.Errors(), c.warns)
		}
	}
}

// The acceptance suite cannot see warnings, so this calls Create directly.
func TestPackageFeedCreateWarnsOnFailedUpdate(t *testing.T) {
	for _, c := range []struct {
		status string
		warns  int
	}{
		{"ok", 0},
		{"apk update failed (exit 1)", 1},
	} {
		ctx := context.Background()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/"+packageFeedCollection {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "custom", "managed": true, "name": "custom", "url": "http://example.test/feed",
				"filename": "custom.list", "enabled": true, "update_status": c.status,
			})
		}))

		r := &packageFeedResource{client: client.New(srv.URL, "tok", false, "test")}
		schemaResp := &fwresource.SchemaResponse{}
		r.Schema(ctx, fwresource.SchemaRequest{}, schemaResp)
		typ := schemaResp.Schema.Type().TerraformType(ctx)
		plan := tfsdk.Plan{Schema: schemaResp.Schema, Raw: tftypes.NewValue(typ, nil)}
		if d := plan.Set(ctx, &packageFeedModel{
			ID: types.StringUnknown(), Managed: types.BoolUnknown(),
			Name: types.StringValue("custom"), URL: types.StringValue("http://example.test/feed"),
			Filename: types.StringUnknown(), Enabled: types.BoolUnknown(), UpdateStatus: types.StringUnknown(),
		}); d.HasError() {
			t.Fatalf("plan: %v", d.Errors())
		}
		resp := &fwresource.CreateResponse{
			State: tfsdk.State{Schema: schemaResp.Schema, Raw: tftypes.NewValue(typ, nil)},
		}
		r.Create(ctx, fwresource.CreateRequest{Plan: plan}, resp)
		srv.Close()

		if resp.Diagnostics.HasError() {
			t.Fatalf("status %q: create failed: %v", c.status, resp.Diagnostics.Errors())
		}
		warns := resp.Diagnostics.Warnings()
		if len(warns) != c.warns {
			t.Fatalf("status %q: %d warnings, want %d: %v", c.status, len(warns), c.warns, warns)
		}
		if c.warns > 0 && !strings.Contains(warns[0].Detail(), c.status) {
			t.Errorf("status %q: the warning does not quote the status: %q", c.status, warns[0].Detail())
		}
		var got packageFeedModel
		resp.Diagnostics.Append(resp.State.Get(ctx, &got)...)
		if got.UpdateStatus.ValueString() != c.status {
			t.Errorf("status %q: state has update_status %v", c.status, got.UpdateStatus)
		}
	}
}

func TestAccPackageFeedKeepsUpdateStatus(t *testing.T) {
	m := newMockUAPI()
	defer m.Close()
	cfg := providerHCL(m.URL) + `
resource "uapi_package_feed" "f" {
  name = "custom"
  url  = "http://example.test/feed"
}`
	resource.Test(t, resource.TestCase{
		ProtoV6ProviderFactories: accProviders(),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check:  resource.TestCheckResourceAttr("uapi_package_feed.f", "update_status", "ok"),
			},
			{
				// a refresh reads the feed, and uapi returns no update_status to a read
				Config: cfg + `
data "uapi_package_feed" "d" {
  id = uapi_package_feed.f.id
}`,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("uapi_package_feed.f", "update_status", "ok"),
					resource.TestCheckResourceAttr("data.uapi_package_feed.d", "url", "http://example.test/feed"),
					resource.TestCheckNoResourceAttr("data.uapi_package_feed.d", "update_status"),
				),
			},
		},
	})
}
