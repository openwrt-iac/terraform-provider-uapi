package provider

import (
	"context"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	tfresource "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
)

const openvpnState35 = `{"id":"office","managed":true,"etag":"\"ovpn1\"","enabled":false,
	"client":true,"dev":"tun0","proto":"udp","remote":["vpn.example.com 1194"],
	"ca":"/etc/openvpn/office/ca.crt","key":"/etc/openvpn/office/client.key","has_key":true,
	"tls_auth":"/etc/openvpn/office/ta.key","has_tls_auth":true,"pkcs12":null,"has_pkcs12":false,
	"status":"/var/run/openvpn.office.status","comp_lzo":"adaptive","ncp_disable":true,"verb":3}`

func runMove(t *testing.T, providerAddr, typeName, sourceJSON string) *resource.MoveStateResponse {
	t.Helper()
	ctx := context.Background()
	r := &networkInterfaceResource{}
	schemaResp := &resource.SchemaResponse{}
	r.Schema(ctx, resource.SchemaRequest{}, schemaResp)
	req := resource.MoveStateRequest{
		SourceProviderAddress: providerAddr,
		SourceTypeName:        typeName,
		SourceRawState:        &tfprotov6.RawState{JSON: []byte(sourceJSON)},
	}
	resp := &resource.MoveStateResponse{
		TargetState: tfsdk.State{
			Schema: schemaResp.Schema,
			Raw:    tftypes.NewValue(schemaResp.Schema.Type().TerraformType(ctx), nil),
		},
	}
	for _, m := range r.MoveState(ctx) {
		m.StateMover(ctx, req, resp)
	}
	if resp.Diagnostics.HasError() {
		t.Fatalf("move failed: %v", resp.Diagnostics.Errors())
	}
	return resp
}

func TestMoveOpenvpnInstance(t *testing.T) {
	s := runMove(t, "registry.terraform.io/openwrt-iac/uapi", "uapi_openvpn_instance", openvpnState35).TargetState
	for attr, want := range map[string]string{
		"id":        "office",
		"proto":     "openvpn",
		"ovpnproto": "udp",
		"dev":       "tun0",
		"ca":        "/etc/openvpn/office/ca.crt",
		"key":       "/etc/openvpn/office/client.key",
		"tls_auth":  "/etc/openvpn/office/ta.key",
		"pkcs12":    "<null>",
		"etag":      "<null>",
	} {
		if got := attrString(t, s, attr); got != want {
			t.Errorf("%s = %q, want %q", attr, got, want)
		}
	}
	if got := stringList(t, s, "remote"); strings.Join(got, ",") != "vpn.example.com 1194" {
		t.Errorf("remote = %v, want it carried over", got)
	}
	var disabled types.Bool
	s.GetAttribute(context.Background(), path.Root("disabled"), &disabled)
	if !disabled.IsNull() {
		t.Errorf("disabled = %v, want null: the copy does not turn enabled into disabled", disabled)
	}
}

// The OpenTofu registry gives the same provider another host.
func TestMoveOpenvpnInstance_opentofuAddress(t *testing.T) {
	s := runMove(t, "registry.opentofu.org/openwrt-iac/uapi", "uapi_openvpn_instance", openvpnState35).TargetState
	if got := attrString(t, s, "ovpnproto"); got != "udp" {
		t.Errorf("ovpnproto = %q, want udp", got)
	}
}

// A source that is not a uapi_openvpn_instance of this provider gets no state,
// so the framework reports that no mover takes it.
func TestMoveOpenvpnInstance_otherSourceIsLeft(t *testing.T) {
	for _, c := range []struct{ addr, typ string }{
		{"registry.terraform.io/openwrt-iac/uapi", "uapi_network_device"},
		{"registry.terraform.io/someone/uapi", "uapi_openvpn_instance"},
	} {
		resp := runMove(t, c.addr, c.typ, openvpnState35)
		if !resp.TargetState.Raw.IsNull() {
			t.Errorf("%s %s: target state set, want it left null", c.addr, c.typ)
		}
	}
}

// copyOpenvpnToNetwork does what the first boot on OpenWrt main does: the
// openvpn package copies the instance into /etc/config/network under the same
// name, and uapi 4.0 no longer serves openvpn/instances. `proto` is the
// transport there, and `ovpnproto` here.
func (m *mockUAPI) copyOpenvpnToNetwork(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inst := m.store["/openvpn/instances"][id]
	iface := map[string]any{"id": id, "managed": inst["managed"], "proto": "openvpn", "ovpnproto": inst["proto"]}
	for k, v := range inst {
		if slices.Contains(ovpnFields, k) && !strings.HasPrefix(k, "has_") {
			iface[k] = v
		}
	}
	if m.store["/network/interfaces"] == nil {
		m.store["/network/interfaces"] = map[string]map[string]any{}
	}
	m.store["/network/interfaces"][id] = iface
	delete(m.store, "/openvpn/instances")
}

// A uapi_openvpn_instance that provider 3.5 wrote moves into
// uapi_network_interface with a `moved` block, after the upgrade of the router.
// Provider 3.5 comes from the registry, so the state has the shape that it
// writes, and the type no longer exists in the provider that takes it.
func TestAccOpenvpnInstanceMovesToNetworkInterface(t *testing.T) {
	// plugin-testing serves the in-process provider as hashicorp/uapi by default,
	// and a user moves the state within one provider address.
	t.Setenv("TF_ACC_PROVIDER_NAMESPACE", "openwrt-iac")
	m := newMockUAPI()
	defer m.Close()
	tfresource.Test(t, tfresource.TestCase{
		TerraformVersionChecks: []tfversion.TerraformVersionCheck{tfversion.SkipBelow(tfversion.Version1_8_0)},
		PreCheck: func() {
			c, err := net.DialTimeout("tcp", "registry.terraform.io:443", 5*time.Second)
			if err != nil {
				t.Skipf("step 1 downloads provider 3.5.0, and the registry is out of reach: %v", err)
			}
			_ = c.Close()
		},
		Steps: []tfresource.TestStep{
			{
				ExternalProviders: map[string]tfresource.ExternalProvider{
					"uapi": {Source: "registry.terraform.io/openwrt-iac/uapi", VersionConstraint: "3.5.0"},
				},
				Config: providerHCL(m.URL) + `
resource "uapi_openvpn_instance" "office" {
  id       = "office"
  enabled  = false
  client   = true
  dev      = "tun0"
  proto    = "udp"
  remote   = ["vpn.example.com 1194"]
  ca       = "/etc/openvpn/office/ca.crt"
  key      = "/etc/openvpn/office/client.key"
  status   = "/var/run/openvpn.office.status"
  verb     = 3
}
`,
			},
			{
				PreConfig:                func() { m.copyOpenvpnToNetwork("office") },
				ProtoV6ProviderFactories: accProviders(),
				Config: providerHCL(m.URL) + `
moved {
  from = uapi_openvpn_instance.office
  to   = uapi_network_interface.office
}

resource "uapi_network_interface" "office" {
  id        = "office"
  proto     = "openvpn"
  client    = true
  dev       = "tun0"
  ovpnproto = "udp"
  remote    = ["vpn.example.com 1194"]
  ca        = "/etc/openvpn/office/ca.crt"
  key       = "/etc/openvpn/office/client.key"
  verb      = 3
}
`,
				ConfigPlanChecks: tfresource.ConfigPlanChecks{
					PreApply: []plancheck.PlanCheck{
						plancheck.ExpectResourceAction("uapi_network_interface.office", plancheck.ResourceActionNoop),
					},
				},
				Check: tfresource.ComposeAggregateTestCheckFunc(
					tfresource.TestCheckResourceAttr("uapi_network_interface.office", "ovpnproto", "udp"),
					tfresource.TestCheckResourceAttr("uapi_network_interface.office", "key", "/etc/openvpn/office/client.key"),
					tfresource.TestCheckResourceAttr("uapi_network_interface.office", "has_key", "true"),
				),
			},
		},
	})
}
