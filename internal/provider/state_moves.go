package provider

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/resource"
)

var _ resource.ResourceWithMoveState = &networkInterfaceResource{}

// MoveState takes a uapi_openvpn_instance of provider 3.x through a `moved`
// block. uapi 4.0 removed openvpn/instances, and the openvpn package of OpenWrt
// main copies each instance into /etc/config/network under the same name, so
// the section keeps its id.
func (r *networkInterfaceResource) MoveState(context.Context) []resource.StateMover {
	return []resource.StateMover{{StateMover: r.moveOpenvpnInstance}}
}

func (r *networkInterfaceResource) moveOpenvpnInstance(ctx context.Context, req resource.MoveStateRequest, resp *resource.MoveStateResponse) {
	if req.SourceTypeName != "uapi_openvpn_instance" || !strings.HasSuffix(req.SourceProviderAddress, "/openwrt-iac/uapi") {
		return
	}
	if req.SourceRawState == nil {
		resp.Diagnostics.AddError("Missing source state", "Terraform sent no state of the uapi_openvpn_instance to move.")
		return
	}
	var raw map[string]any
	if err := json.Unmarshal(req.SourceRawState.JSON, &raw); err != nil {
		resp.Diagnostics.AddError("Could not read the source state",
			"The saved state of the uapi_openvpn_instance is not valid JSON, so it cannot move.\n\n"+err.Error())
		return
	}
	// `enabled` does not become `disabled`: the copy on the router does not turn it
	// into one either, so only the refresh knows if the tunnel runs.
	raw["ovpnproto"] = raw["proto"]
	raw["proto"] = "openvpn"
	var m networkInterfaceModel
	ds := newDiagsink(&resp.Diagnostics)
	r.read(ctx, raw, &m, ds)
	// The write-only paths come from the configuration, and no read gives them.
	// The etag stays null: it is the etag of a section of another package, so an
	// apply with -refresh=false would send a stale If-Match.
	m.Key = strVal(raw, "key")
	m.TlsAuth = strVal(raw, "tls_auth")
	m.Pkcs12 = strVal(raw, "pkcs12")
	resp.Diagnostics.Append(resp.TargetState.Set(ctx, &m)...)
}
