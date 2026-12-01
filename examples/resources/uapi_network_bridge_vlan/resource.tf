resource "uapi_network_bridge_vlan" "example" {
  device = "br-lan"
  vlan   = 10
}
