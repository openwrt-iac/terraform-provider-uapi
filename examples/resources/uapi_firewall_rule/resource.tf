resource "uapi_firewall_rule" "example" {
  name   = "allow-wireguard"
  target = "ACCEPT"
  match = {
    src_zone  = "wan"
    proto     = ["udp"]
    dest_port = ["51820"]
  }
}
