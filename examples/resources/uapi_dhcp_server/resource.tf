resource "uapi_dhcp_server" "example" {
  interface = "guest"
  dhcpv4    = "server"
  start     = 100
  limit     = 150
}
