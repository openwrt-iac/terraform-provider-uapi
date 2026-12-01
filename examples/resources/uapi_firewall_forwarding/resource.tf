resource "uapi_firewall_forwarding" "example" {
  src  = "lan"
  dest = "wan"
}
